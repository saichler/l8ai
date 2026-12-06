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

package masking

import (
	"hash/fnv"
	"sync"
)

// DefaultTextCacheSize is how many masked messages a TextCache keeps in each
// of its two generations.
const DefaultTextCacheSize = 200000

// TextCache keeps the masked text of conversation messages, so a message is
// masked once and not again on every turn that sends it to the LLM in the
// conversation's history. Tokens are deterministic (HMAC of the conversation
// and the value), so the cached text is exactly what masking it again would
// give; the cache also keeps the message's tokens, to restore them in the
// answer.
//
// An entry is keyed by conversation, message ID and a hash of the text, so a
// changed text is masked again. A message without sensitive values costs only
// its key. Eviction is by generation: when the current generation is full it
// becomes the old one and a new one starts; a hit in the old generation moves
// the entry to the current one.
type TextCache struct {
	mtx  sync.Mutex
	cur  map[textKey]*maskedText
	old  map[textKey]*maskedText
	size int
}

type textKey struct {
	conversationId string
	messageId      string
	sum            uint64
	length         int
}

// maskedText is a message's masked text and tokens; nil fields: the text has
// no sensitive values and is sent as it is.
type maskedText struct {
	text   string
	values map[string]interface{}
}

var unchanged = &maskedText{}

// NewTextCache returns a cache of up to size messages per generation
// (DefaultTextCacheSize if size <= 0).
func NewTextCache(size int) *TextCache {
	if size <= 0 {
		size = DefaultTextCacheSize
	}
	return &TextCache{cur: make(map[textKey]*maskedText), size: size}
}

func (this *TextCache) get(k textKey) (*maskedText, bool) {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	if e, ok := this.cur[k]; ok {
		return e, true
	}
	if e, ok := this.old[k]; ok {
		delete(this.old, k)
		this.putLocked(k, e)
		return e, true
	}
	return nil, false
}

func (this *TextCache) put(k textKey, e *maskedText) {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	this.putLocked(k, e)
}

func (this *TextCache) putLocked(k textKey, e *maskedText) {
	if len(this.cur) >= this.size {
		this.old = this.cur
		this.cur = make(map[textKey]*maskedText, this.size)
	}
	this.cur[k] = e
}

// Len is the number of cached messages.
func (this *TextCache) Len() int {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	return len(this.cur) + len(this.old)
}

func textSum(text string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(text))
	return h.Sum64()
}

// UseCache makes MaskMessage reuse the masked messages of cache.
func (this *Masker) UseCache(cache *TextCache) {
	this.cache = cache
}

// MaskMessage is MaskText of the text of message messageId, masked once per
// conversation through the masker's cache (see UseCache); without a cache or
// a message ID it is MaskText.
func (this *Masker) MaskMessage(messageId, text string) string {
	if this.cache == nil || messageId == "" {
		return this.MaskText(text)
	}
	k := textKey{conversationId: this.conversationId, messageId: messageId, sum: textSum(text), length: len(text)}
	if e, ok := this.cache.get(k); ok {
		if e.values == nil {
			return text
		}
		this.mtx.Lock()
		for token, value := range e.values {
			this.values[token] = value
		}
		this.mtx.Unlock()
		return e.text
	}
	rec := make(map[string]interface{})
	masked := this.maskText(text, rec)
	if len(rec) == 0 {
		this.cache.put(k, unchanged)
	} else {
		this.cache.put(k, &maskedText{text: masked, values: rec})
	}
	return masked
}
