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

package chat

import (
	"errors"
	"reflect"
	"sort"
	"sync"

	aicommon "github.com/saichler/l8ai/go/ai/common"
	"github.com/saichler/l8ai/go/types/l8ai"
	"github.com/saichler/l8types/go/ifs"
	"github.com/saichler/l8types/go/types/l8api"
	"github.com/saichler/l8utils/go/utils/cache"
)

// conversationStore holds the published header of every owned conversation,
// by conversation ID, with an index of each user's conversations. No request
// goes over all the conversations: a read looks only at the requester's own
// (or at the one it names), and a push only at the registrations of the
// conversation's members.
//
// A published header is never changed, only replaced, so it can be read
// without a lock. The lock guards the maps only and is never held while a
// query is matched.
type conversationStore struct {
	inst *Instance

	mtx     sync.RWMutex
	headers map[string]*l8ai.ChatConversation // conversationId -> published header
	byUser  map[string]map[string]bool        // userId -> conversationIds

	subs *conversationSubscriptions
}

func newConversationStore(inst *Instance) *conversationStore {
	return &conversationStore{
		inst:    inst,
		headers: make(map[string]*l8ai.ChatConversation),
		byUser:  make(map[string]map[string]bool),
		subs:    newConversationSubscriptions(),
	}
}

// publish stores a conversation's new header, which must not be changed
// afterwards, and pushes it to the browsers registered for it.
func (this *conversationStore) publish(h *l8ai.ChatConversation) error {
	this.mtx.Lock()
	old := this.headers[h.ConversationId]
	this.headers[h.ConversationId] = h
	if old != nil {
		for _, m := range old.Members {
			if m != nil && !hasMember(h, m.UserId) {
				this.unindex(m.UserId, h.ConversationId)
			}
		}
	}
	for _, m := range h.Members {
		if m == nil {
			continue
		}
		ids := this.byUser[m.UserId]
		if ids == nil {
			ids = make(map[string]bool)
			this.byUser[m.UserId] = ids
		}
		ids[h.ConversationId] = true
	}
	this.mtx.Unlock()
	return this.push(h, old == nil)
}

// remove drops a conversation that leaves this instance. Nothing is pushed:
// the conversation still exists, on its new owner.
func (this *conversationStore) remove(conversationId string) {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	h := this.headers[conversationId]
	if h == nil {
		return
	}
	delete(this.headers, conversationId)
	for _, m := range h.Members {
		if m != nil {
			this.unindex(m.UserId, conversationId)
		}
	}
}

// unindex removes a conversation from a user's index. The caller holds mtx.
func (this *conversationStore) unindex(userId, conversationId string) {
	ids := this.byUser[userId]
	delete(ids, conversationId)
	if len(ids) == 0 {
		delete(this.byUser, userId)
	}
}

// idsOf returns the IDs of the user's conversations.
func (this *conversationStore) idsOf(userId string) []string {
	this.mtx.RLock()
	defer this.mtx.RUnlock()
	result := make([]string, 0, len(this.byUser[userId]))
	for id := range this.byUser[userId] {
		result = append(result, id)
	}
	return result
}

// candidates returns the headers a user's query can match: the conversation
// it names, when every match must have that ID, otherwise all of the user's.
func (this *conversationStore) candidates(q ifs.IQuery, userId string) []*l8ai.ChatConversation {
	conversationId, named := aicommon.RequiredValue(q, "conversationId")
	this.mtx.RLock()
	defer this.mtx.RUnlock()
	if named {
		if h := this.headers[conversationId]; h != nil {
			if !hasMember(h, userId) {
				return nil
			}
			return []*l8ai.ChatConversation{h}
		}
	}
	result := make([]*l8ai.ChatConversation, 0, len(this.byUser[userId]))
	for id := range this.byUser[userId] {
		result = append(result, this.headers[id])
	}
	return result
}

// get answers the user's query with their conversations. With Register it
// also registers the client component for live pushes. The registration is
// added before the headers are read and stays locked until its page is known,
// so a header published meanwhile is either in the answer or pushed.
func (this *conversationStore) get(q ifs.IQuery, userId string) ([]interface{}, *l8api.L8MetaData, error) {
	if q.IsAggregate() && q.Having() != nil {
		return nil, nil, errors.New("chat: a conversation query cannot use having")
	}
	if q.AAAId() == "" || q.Register() != l8api.L8Register_L8_REGISTER_REGISTER {
		page, metadata := this.read(q, userId)
		return scopedOf(page), metadata, nil
	}
	sub := &conversationSubscriber{aaaId: q.AAAId(), registerId: q.RegisterId(), userId: userId, query: q}
	sub.mtx.Lock()
	defer sub.mtx.Unlock()
	this.subs.register(sub)
	page, metadata := this.read(q, userId)
	sub.setPage(page)
	return scopedOf(page), metadata, nil
}

// row is one conversation of a query's result.
type row struct {
	header *l8ai.ChatConversation // the published header, for matching and sorting
	scoped *l8ai.ChatConversation // the copy the requester may see
}

// read returns the query's page of the user's conversations, and the metadata
// of the whole result with the first page. An aggregate has only metadata.
func (this *conversationStore) read(q ifs.IQuery, userId string) ([]*row, *l8api.L8MetaData) {
	metadata := &l8api.L8MetaData{KeyCount: &l8api.L8Count{Counts: make(map[string]float64)},
		ValueCount: make(map[string]*l8api.L8Count)}
	matched := make([]*l8ai.ChatConversation, 0)
	for _, h := range this.candidates(q, userId) {
		if q.Match(h) {
			matched = append(matched, h)
		}
	}
	if q.IsAggregate() {
		items := make([]interface{}, len(matched))
		for i, h := range matched {
			items[i] = h
		}
		cache.PackAggregateResults(q.Aggregate(items), q.Aggregates(), q.GroupBy(), metadata)
		return nil, metadata
	}
	rows := make([]*row, 0, len(matched))
	for _, h := range matched {
		// A header blanked by the scope has no members left: it is not returned.
		if scoped := this.scope(h, q.AAAId()); scoped != nil && hasMember(scoped, userId) {
			rows = append(rows, &row{header: h, scoped: scoped})
		}
	}
	if len(rows) > 0 {
		metadata.KeyCount.Counts[cache.Total] = float64(len(rows))
	}
	sort.Slice(rows, func(i, j int) bool { return sortsBefore(q, rows[i].header, rows[j].header) })
	start, end := 0, len(rows)
	if limit := int(q.Limit()); limit > 0 {
		start = int(q.Page()) * limit
		if start < 0 || start > len(rows) {
			start = len(rows)
		}
		if end > start+limit {
			end = start + limit
		}
	}
	if q.Page() != 0 {
		metadata = nil
	}
	return rows[start:end], metadata
}

// scope returns a copy of the header with only what the session may see, or
// nil when it may not see it. ScopeItem can blank fields of the element it is
// given, so it never gets the published header.
func (this *conversationStore) scope(h *l8ai.ChatConversation, aaaId string) *l8ai.ChatConversation {
	c := cloneConversation(h)
	r := this.inst.vnic.Resources()
	if aaaId == "" || r.Security() == nil {
		return c
	}
	scoped, _ := r.Security().ScopeItem(r, c, r.SysConfig().LocalUuid, aaaId).(*l8ai.ChatConversation)
	return scoped
}

func scopedOf(rows []*row) []interface{} {
	result := make([]interface{}, len(rows))
	for i, r := range rows {
		result[i] = r.scoped
	}
	return result
}

// sortsBefore is the order of a query's results: by its sort-by value, or by
// conversation ID, always ascending, when it has none.
func sortsBefore(q ifs.IQuery, a, b *l8ai.ChatConversation) bool {
	if q.SortBy() != "" {
		va, vb := q.SortByValue(a), q.SortByValue(b)
		if va != nil && vb != nil {
			if lessThan(va, vb) {
				return !q.Descending()
			}
			if lessThan(vb, va) {
				return q.Descending()
			}
		}
	}
	return a.ConversationId < b.ConversationId
}

// lessThan compares two values of the same header field.
func lessThan(a, b interface{}) bool {
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	if va.Kind() != vb.Kind() {
		return false
	}
	switch va.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return va.Int() < vb.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return va.Uint() < vb.Uint()
	case reflect.Float32, reflect.Float64:
		return va.Float() < vb.Float()
	case reflect.String:
		return va.String() < vb.String()
	}
	return false
}
