/*
 * © 2025 Sharon Aicler (saichler@gmail.com)
 *
 * Layer 8 Ecosystem is licensed under the Apache License, Version 2.0.
 * You may obtain a copy of the License at:
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

// Package masking keeps sensitive values away from the LLM (plan §7.6).
//
// What is sensitive is declared in the models, never guessed: a field of a
// .proto message annotated [(l8reflect.aimask) = true] (l8types
// decorators.proto) is masked, any other field is not. The introspector reads
// the annotation when it builds the model's node, and keeps it as the node's
// Aimask decorator; the masker reads that decorator.
//
// A masked value is replaced by a deterministic token, [MASK_<6 base32 of
// HMAC(secret, conversationId|value)>], so the same value has the same token
// in a conversation across turns and agent instances, and restored in the
// answer shown to the user. Each call builds its own unmask map; nothing is
// shared or persisted.
package masking

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/saichler/l8reflect/go/reflect/helping"
	"github.com/saichler/l8types/go/ifs"
	"github.com/saichler/l8types/go/types/l8reflect"
)

var (
	// Free text (user messages, summaries) has no fields to read an
	// annotation from: the user's own SSNs, amounts, emails and phones are
	// masked by their shape.
	ssnRegex   = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	moneyRegex = regexp.MustCompile(`\$[\d,]+(?:\.\d{2})?`)
	emailRegex = regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b`)
	phoneRegex = regexp.MustCompile(`\(?\d{3}\)?[\s\-]?\d{3}[\s\-]?\d{4}`)

	tokenRegex       = regexp.MustCompile(`\[(MASK|NAME|MONEY)_[A-Z2-7]{6}\]`)
	quotedTokenRegex = regexp.MustCompile(`"\[(MASK|NAME|MONEY)_[A-Z2-7]{6}\]"`)
	// An aggregate of a query result (KeyCount): "sum(salary.amount)".
	aggregateRegex = regexp.MustCompile(`^\s*[A-Za-z_]+\s*\(\s*([A-Za-z0-9_.]+)\s*\)\s*$`)
)

// Resolver returns the introspector's node of a model by its type name, or nil.
type Resolver func(model string) *l8reflect.L8Node

// NodeResolver resolves models through the registry of the agent, where the
// adopter registered its types, and the introspector, which holds their
// decorators.
func NodeResolver(resources ifs.IResources) Resolver {
	return func(model string) *l8reflect.L8Node {
		if resources == nil || model == "" {
			return nil
		}
		info, err := resources.Registry().Info(model)
		if err != nil || info == nil {
			return nil
		}
		instance, err := info.NewInstance()
		if err != nil {
			return nil
		}
		node, err := resources.Introspector().Inspect(instance)
		if err != nil {
			return nil
		}
		return node
	}
}

// isMasked reports whether field name of node is annotated
// [(l8reflect.aimask) = true]: it is in the node's Aimask decorator.
func isMasked(node *l8reflect.L8Node, name string) bool {
	return helping.FieldHasDecorator(node, l8reflect.L8DecoratorType_Aimask, name)
}

// Masker masks the text of one LLM call (or one turn) of a conversation and
// restores the tokens in the answer.
type Masker struct {
	resolve        Resolver
	secret         []byte
	conversationId string

	mtx    sync.Mutex
	values map[string]interface{} // token → value
	cache  *TextCache             // masked messages kept across turns (UseCache)
}

func NewMasker(resolve Resolver, secret []byte, conversationId string) *Masker {
	return &Masker{resolve: resolve, secret: secret, conversationId: conversationId,
		values: make(map[string]interface{})}
}

// token returns the deterministic token of a value and records it for unmasking.
func (this *Masker) token(prefix string, value interface{}) string {
	return this.tokenInto(prefix, value, nil)
}

// tokenInto is token, also recording the token in rec when rec is not nil.
func (this *Masker) tokenInto(prefix string, value interface{}, rec map[string]interface{}) string {
	mac := hmac.New(sha256.New, this.secret)
	mac.Write([]byte(this.conversationId + "|" + canonical(value)))
	sum := base32.StdEncoding.EncodeToString(mac.Sum(nil))
	token := "[" + prefix + "_" + sum[:6] + "]"
	this.mtx.Lock()
	this.values[token] = value
	this.mtx.Unlock()
	if rec != nil {
		rec[token] = value
	}
	return token
}

// MaskText masks the obvious sensitive patterns of free text (user and
// assistant messages, summaries): SSNs, money amounts, emails and phones.
func (this *Masker) MaskText(text string) string {
	return this.maskText(text, nil)
}

// maskText is MaskText, recording the tokens it makes in rec (if not nil).
func (this *Masker) maskText(text string, rec map[string]interface{}) string {
	text = ssnRegex.ReplaceAllStringFunc(text, func(m string) string { return this.tokenInto("MASK", m, rec) })
	text = moneyRegex.ReplaceAllStringFunc(text, func(m string) string { return this.tokenInto("MONEY", m, rec) })
	text = emailRegex.ReplaceAllStringFunc(text, func(m string) string { return this.tokenInto("NAME", m, rec) })
	return phoneRegex.ReplaceAllStringFunc(text, func(m string) string { return this.tokenInto("NAME", m, rec) })
}

// MaskJSON masks the aimask fields of a tool result about model (a record, a
// list of records or aggregates). A result about no model holds no record
// values and is returned as is. A result about a model that can't be resolved,
// or that isn't JSON, is an error: it is never sent to the LLM unmasked.
func (this *Masker) MaskJSON(jsonText, model string) (string, error) {
	if model == "" {
		return jsonText, nil
	}
	var node *l8reflect.L8Node
	if this.resolve != nil {
		node = this.resolve(model)
	}
	if node == nil {
		return "", errors.New("cannot mask the result: model " + model + " is not registered")
	}
	var data interface{}
	if err := json.Unmarshal([]byte(jsonText), &data); err != nil {
		return "", errors.New("cannot mask the result about " + model + ": it is not JSON")
	}
	out, err := json.Marshal(this.maskValue(data, node))
	if err != nil {
		return "", errors.New("cannot mask the result about " + model + ": " + err.Error())
	}
	return string(out), nil
}

// maskValue walks a JSON value of the model of node. Keys that are not fields
// of the node (the list wrapper, metadata) are walked with the node, so the
// records inside are still masked.
func (this *Masker) maskValue(data interface{}, node *l8reflect.L8Node) interface{} {
	switch v := data.(type) {
	case map[string]interface{}:
		result := make(map[string]interface{}, len(v))
		for key, val := range v {
			name, attr := attributeOf(node, key)
			switch {
			case attr == nil:
				if isScalar(val) && pathMasked(node, aggregateField(key)) {
					result[key] = this.maskAll(val)
				} else {
					result[key] = this.maskValue(val, node)
				}
			case isMasked(node, name):
				result[key] = this.maskAll(val)
			case helping.IsLeaf(attr):
				result[key] = val
			case attr.IsMap:
				result[key] = this.maskMap(val, attr)
			default:
				result[key] = this.maskValue(val, attr)
			}
		}
		return result
	case []interface{}:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = this.maskValue(item, node)
		}
		return result
	}
	return data
}

// maskMap walks the values of a map field whose values are messages.
func (this *Masker) maskMap(val interface{}, node *l8reflect.L8Node) interface{} {
	m, ok := val.(map[string]interface{})
	if !ok {
		return val
	}
	result := make(map[string]interface{}, len(m))
	for k, item := range m {
		result[k] = this.maskValue(item, node)
	}
	return result
}

// maskAll replaces a masked value: a list item by item (the LLM can still
// count them), anything else (a scalar, a map, a whole message) as one token.
func (this *Masker) maskAll(val interface{}) interface{} {
	if val == nil {
		return nil
	}
	if list, ok := val.([]interface{}); ok {
		result := make([]interface{}, len(list))
		for i, item := range list {
			result[i] = this.maskAll(item)
		}
		return result
	}
	return this.token("MASK", val)
}

// Unmask restores every token in the model's answer for display.
func (this *Masker) Unmask(text string) string {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	return tokenRegex.ReplaceAllStringFunc(text, func(token string) string {
		v, ok := this.values[token]
		if !ok {
			return token
		}
		return display(v)
	})
}

// UnmaskRaw restores the raw values, for the model's tool arguments: a quoted
// token of a number, an object or a list becomes that JSON value.
func (this *Masker) UnmaskRaw(text string) string {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	text = quotedTokenRegex.ReplaceAllStringFunc(text, func(quoted string) string {
		v, ok := this.values[quoted[1:len(quoted)-1]]
		if !ok {
			return quoted
		}
		if _, isString := v.(string); isString {
			data, _ := json.Marshal(v)
			return string(data)
		}
		return canonical(v)
	})
	return tokenRegex.ReplaceAllStringFunc(text, func(token string) string {
		v, ok := this.values[token]
		if !ok {
			return token
		}
		return plain(v)
	})
}

// aggregateFunctions are the aggregate functions of the query language
// (l8ql), whose results it names "<function><Field>": sum(age) → "sumAge",
// sum(salary.amount) → "sumSalary.amount".
var aggregateFunctions = []string{"count", "sum", "avg", "min", "max"}

// aggregateField returns the field path of an aggregate key, or the key
// itself. Both forms are read: the expression ("sum(a.b)" → "a.b") and the
// result name the query language gives it ("sumA.b" → "a.b"). pathMasked
// matches names case-insensitively, so the capital the alias adds is fine.
func aggregateField(key string) string {
	if m := aggregateRegex.FindStringSubmatch(key); m != nil {
		return m[1]
	}
	for _, fn := range aggregateFunctions {
		if len(key) > len(fn) && strings.HasPrefix(key, fn) {
			if c := key[len(fn)]; c >= 'A' && c <= 'Z' {
				return key[len(fn):]
			}
		}
	}
	return key
}

// pathMasked reports whether a field path of node ("salary.amount",
// "base_salary") goes through an aimask field.
func pathMasked(node *l8reflect.L8Node, path string) bool {
	if path == "" || path == "*" {
		return false
	}
	for _, part := range strings.Split(path, ".") {
		name, attr := attributeOf(node, part)
		if attr == nil {
			return false
		}
		if isMasked(node, name) {
			return true
		}
		node = attr
	}
	return false
}

// attributeOf returns the attribute of node, and its Go field name, that a
// JSON key or a query field names. Names are matched as the query language
// does: case-insensitively, with or without underscores, so "string_data",
// "stringData" and "StringData" are the same field.
func attributeOf(node *l8reflect.L8Node, key string) (string, *l8reflect.L8Node) {
	if node == nil || node.Attributes == nil {
		return "", nil
	}
	if attr, ok := node.Attributes[key]; ok {
		return key, attr
	}
	want := loose(key)
	for name, attr := range node.Attributes {
		if loose(name) == want {
			return name, attr
		}
	}
	return "", nil
}

func loose(name string) string {
	return strings.ToLower(strings.ReplaceAll(name, "_", ""))
}

func isScalar(v interface{}) bool {
	switch v.(type) {
	case map[string]interface{}, []interface{}, nil:
		return false
	}
	return true
}

func canonical(value interface{}) string {
	if s, ok := value.(string); ok {
		return s
	}
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(data)
}

func plain(value interface{}) string {
	switch v := value.(type) {
	case string:
		return v
	case float64:
		return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.2f", v), "0"), ".")
	}
	return canonical(value)
}

// display shows a masked value to the user: a Money message
// ({amount (cents), currencyCode}) as a currency amount, anything else as is.
func display(value interface{}) string {
	if m, ok := value.(map[string]interface{}); ok {
		if cents, ok := number(m["amount"]); ok {
			code, _ := m["currencyCode"].(string)
			return withCurrency(cents/100, code)
		}
	}
	return plain(value)
}

func number(v interface{}) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case string:
		var f float64
		_, err := fmt.Sscanf(n, "%g", &f)
		return f, err == nil
	}
	return 0, false
}

func withCurrency(amount float64, code string) string {
	if code == "" || strings.EqualFold(code, "USD") {
		if amount < 0 {
			return "-$" + grouped(-amount)
		}
		return "$" + grouped(amount)
	}
	return grouped(amount) + " " + strings.ToUpper(code)
}

// grouped formats a number with two decimals and thousands separators.
func grouped(n float64) string {
	raw := fmt.Sprintf("%.2f", n)
	sign := ""
	if strings.HasPrefix(raw, "-") {
		sign, raw = "-", raw[1:]
	}
	parts := strings.SplitN(raw, ".", 2)
	digits := parts[0]
	buff := strings.Builder{}
	for i, ch := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			buff.WriteByte(',')
		}
		buff.WriteRune(ch)
	}
	return sign + buff.String() + "." + parts[1]
}
