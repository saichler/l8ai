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

// Package modelsync keeps l8secure's LLM providers and profiles equal to what
// the providers serve: the model list of a provider is replaced by the answer
// of its /models endpoint, and a profile naming a model that is gone moves to
// a served one. The pickers read those records, so they show only existing
// models. A provider that does not answer is left as it is.
//
// The records are l8secure's types; they are read and written through their
// protobuf descriptors, so l8ai does not depend on l8secure.
package modelsync

import (
	"context"

	"github.com/saichler/l8ai/go/ai/agent/llm"
	"github.com/saichler/l8types/go/ifs"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// l8secure's LLM services.
const (
	providerService = "LlmProv"
	profileService  = "LlmProf"
	serviceArea     = byte(79)
	writeTimeout    = 15
)

// Sync runs one pass over the providers, then over the profiles (l8secure
// accepts a profile only if its provider already lists the model).
func Sync(ctx context.Context, vnic ifs.IVNic, endpoints *llm.Endpoints) {
	served := make(map[string][]string) // provider id → model ids
	for _, provider := range records(vnic, providerService) {
		id := getString(provider, "providerId")
		ids, err := llm.ListModels(ctx, &llm.Profile{Kind: enumName(provider, "kind"),
			BaseURL: getString(provider, "baseUrl"), APIKey: getString(provider, "apiKey")}, endpoints)
		if err != nil {
			vnic.Resources().Logger().Warning("ChatAgent: models of LLM provider ", id, ": ", err.Error())
			continue
		}
		served[id] = ids
		if updated, changed := WithModels(provider, ids); changed {
			put(vnic, providerService, id, updated)
		}
	}
	for _, profile := range records(vnic, profileService) {
		ids := served[getString(profile, "providerId")]
		if updated, changed := WithServedModel(profile, ids); changed {
			put(vnic, profileService, getString(profile, "profileId"), updated)
		}
	}
}

// WithModels returns a copy of the provider listing exactly ids, keeping the
// entries (display names) of the models that stay. changed is false when the
// provider already lists them.
func WithModels(provider proto.Message, ids []string) (proto.Message, bool) {
	updated := proto.Clone(provider)
	msg := updated.ProtoReflect()
	field := msg.Descriptor().Fields().ByJSONName("models")
	if len(ids) == 0 || field == nil || !field.IsList() || field.Message() == nil {
		return nil, false
	}
	old := make(map[string]protoreflect.Value)
	current := msg.Get(field).List()
	for i := 0; i < current.Len(); i++ {
		old[getString(current.Get(i).Message().Interface(), "modelId")] = current.Get(i)
	}
	same := current.Len() == len(ids)
	for _, id := range ids {
		if _, ok := old[id]; !ok {
			same = false
		}
	}
	if same {
		return nil, false
	}
	list := msg.NewField(field).List()
	for _, id := range ids {
		entry, ok := old[id]
		if !ok {
			entry = list.NewElement()
			setString(entry.Message(), "modelId", id)
			setString(entry.Message(), "displayName", id)
		}
		list.Append(entry)
	}
	msg.Set(field, protoreflect.ValueOfList(list))
	return updated, true
}

// WithServedModel returns a copy of the profile using the first of ids when
// its model is not among them. An empty ids changes nothing.
func WithServedModel(profile proto.Message, ids []string) (proto.Message, bool) {
	if len(ids) == 0 {
		return nil, false
	}
	model := getString(profile, "modelId")
	for _, id := range ids {
		if id == model {
			return nil, false
		}
	}
	updated := proto.Clone(profile)
	setString(updated.ProtoReflect(), "modelId", ids[0])
	return updated, true
}

// records returns the local replica of an l8secure service.
func records(vnic ifs.IVNic, service string) []proto.Message {
	result := make([]proto.Message, 0)
	handler, ok := vnic.Resources().Services().ServiceHandler(service, serviceArea)
	if !ok {
		return result
	}
	cache, ok := handler.(ifs.IServiceHandlerCache)
	if !ok {
		return result
	}
	for _, elem := range cache.All() {
		if msg, ok := elem.(proto.Message); ok {
			result = append(result, msg)
		}
	}
	return result
}

func put(vnic ifs.IVNic, service, id string, record proto.Message) {
	resp := vnic.LeaderRequest(service, serviceArea, ifs.PUT, record, writeTimeout)
	if resp != nil && resp.Error() != nil {
		vnic.Resources().Logger().Error("ChatAgent: update ", service, " ", id, ": ", resp.Error().Error())
		return
	}
	vnic.Resources().Logger().Info("ChatAgent: ", service, " ", id, " updated to the served models")
}

func getString(m proto.Message, name string) string {
	msg := m.ProtoReflect()
	field := msg.Descriptor().Fields().ByJSONName(name)
	if field == nil || field.Kind() != protoreflect.StringKind {
		return ""
	}
	return msg.Get(field).String()
}

func setString(msg protoreflect.Message, name, value string) {
	field := msg.Descriptor().Fields().ByJSONName(name)
	if field != nil && field.Kind() == protoreflect.StringKind {
		msg.Set(field, protoreflect.ValueOfString(value))
	}
}

func enumName(m proto.Message, name string) string {
	msg := m.ProtoReflect()
	field := msg.Descriptor().Fields().ByJSONName(name)
	if field == nil || field.Kind() != protoreflect.EnumKind {
		return ""
	}
	value := field.Enum().Values().ByNumber(msg.Get(field).Enum())
	if value == nil {
		return ""
	}
	return string(value.Name())
}
