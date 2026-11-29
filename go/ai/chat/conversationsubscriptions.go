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
	"sync"

	aicommon "github.com/saichler/l8ai/go/ai/common"
	"github.com/saichler/l8ai/go/types/l8ai"
	"github.com/saichler/l8types/go/ifs"
	"github.com/saichler/l8types/go/types/l8notify"
	"github.com/saichler/l8utils/go/utils/notify"
)

// conversationSubscriptions are the browsers' live registrations on
// conversation headers, by the user who registered: only a conversation's
// members can get its header, so a push looks only at their registrations.
// A client component (aaaId + registerId) has at most one; a new one replaces
// it.
type conversationSubscriptions struct {
	mtx    sync.Mutex
	byKey  map[string]*conversationSubscriber
	byUser map[string]map[string]*conversationSubscriber // userId -> by key
}

// conversationSubscriber is one client component's registration.
//
// Page scoping (LiveUpdates): a paged registration is notified only of
// changes to the page it displays, an unpaged one (no limit, or an aggregate)
// of every change its query matches.
type conversationSubscriber struct {
	aaaId      string
	registerId string
	userId     string

	mtx   sync.Mutex // guards the fields below; a query is not matched concurrently
	query ifs.IQuery
	paged bool
	full  bool            // the page holds a whole limit, more may follow it
	keys  map[string]bool // the conversations on the page
	first *l8ai.ChatConversation
	last  *l8ai.ChatConversation
}

func newConversationSubscriptions() *conversationSubscriptions {
	return &conversationSubscriptions{
		byKey:  make(map[string]*conversationSubscriber),
		byUser: make(map[string]map[string]*conversationSubscriber),
	}
}

func (this *conversationSubscriptions) register(sub *conversationSubscriber) {
	key := subscriptionKey(sub.aaaId, sub.registerId)
	this.mtx.Lock()
	defer this.mtx.Unlock()
	this.remove(key)
	this.byKey[key] = sub
	subs := this.byUser[sub.userId]
	if subs == nil {
		subs = make(map[string]*conversationSubscriber)
		this.byUser[sub.userId] = subs
	}
	subs[key] = sub
}

func (this *conversationSubscriptions) unregister(aaaId, registerId string) {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	this.remove(subscriptionKey(aaaId, registerId))
}

// remove deletes a component's registration. The caller holds the lock.
func (this *conversationSubscriptions) remove(key string) {
	sub, ok := this.byKey[key]
	if !ok {
		return
	}
	delete(this.byKey, key)
	subs := this.byUser[sub.userId]
	delete(subs, key)
	if len(subs) == 0 {
		delete(this.byUser, sub.userId)
	}
}

// of returns the registrations of a user.
func (this *conversationSubscriptions) of(userId string) []*conversationSubscriber {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	if len(this.byUser[userId]) == 0 {
		return nil
	}
	result := make([]*conversationSubscriber, 0, len(this.byUser[userId]))
	for _, sub := range this.byUser[userId] {
		result = append(result, sub)
	}
	return result
}

// dropFor removes the users' registrations that name the conversation.
func (this *conversationSubscriptions) dropFor(conversationId string, userIds []string) {
	probe := &l8ai.ChatConversation{ConversationId: conversationId}
	for _, userId := range userIds {
		for _, sub := range this.of(userId) {
			if sub.matches(probe) {
				this.drop(sub)
			}
		}
	}
}

// drop removes the registration unless a new one has replaced it.
func (this *conversationSubscriptions) drop(sub *conversationSubscriber) {
	key := subscriptionKey(sub.aaaId, sub.registerId)
	this.mtx.Lock()
	defer this.mtx.Unlock()
	if this.byKey[key] == sub {
		this.remove(key)
	}
}

// setPage records the page the registering read returned. The caller holds
// sub.mtx.
func (this *conversationSubscriber) setPage(page []*row) {
	limit := int(this.query.Limit())
	if limit <= 0 || this.query.IsAggregate() {
		return
	}
	this.paged = true
	this.full = len(page) >= limit
	this.keys = make(map[string]bool, len(page))
	for _, r := range page {
		this.keys[r.header.ConversationId] = true
	}
	if len(page) > 0 {
		this.first = page[0].header
		this.last = page[len(page)-1].header
	}
}

func (this *conversationSubscriber) matches(h *l8ai.ChatConversation) bool {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	return this.query.Match(h)
}

// wants reports whether a header belongs to what the component displays: it
// matches the query and, for a paged registration, a changed one is on the
// page and a new one sorts onto it.
func (this *conversationSubscriber) wants(h *l8ai.ChatConversation, isNew bool) bool {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	if !this.query.Match(h) {
		return false
	}
	if !this.paged {
		return true
	}
	if !isNew {
		return this.keys[h.ConversationId]
	}
	if this.first != nil && this.query.Page() != 0 && sortsBefore(this.query, h, this.first) {
		return false
	}
	return this.last == nil || !this.full || !sortsBefore(this.query, this.last, h)
}

// push sends a published header to the members' browsers that display it: a
// Post for a new header, otherwise a Put. Nothing is built or sent when there
// are none (an empty AaaIds is never broadcast). As for messages
// (messageStore.push), the store builds the notification. A Put carries the
// new header as its old value too: the previous one is not for a member who
// was just added.
func (this *conversationStore) push(h *l8ai.ChatConversation, isNew bool) error {
	var aaaIds map[string]bool
	for _, m := range h.Members {
		if m == nil {
			continue
		}
		for _, sub := range this.subs.of(m.UserId) {
			if !sub.wants(h, isNew) {
				continue
			}
			if aaaIds == nil {
				aaaIds = make(map[string]bool)
			}
			aaaIds[sub.aaaId] = true
		}
	}
	if len(aaaIds) == 0 {
		return nil
	}
	local := this.inst.vnic.Resources().SysConfig().LocalUuid
	var cn *l8notify.L8NotificationSet
	var err error
	if isNew {
		cn, err = notify.CreateAddNotification(h, aicommon.ChatConvService, h.ConversationId,
			aicommon.ServiceArea, "ChatConversation", local, 1, 0)
	} else {
		cn, err = notify.CreateReplaceNotification(h, h, aicommon.ChatConvService, h.ConversationId,
			aicommon.ServiceArea, "ChatConversation", local, 1, 0)
	}
	if err != nil {
		return err
	}
	cn.AaaIds = aaaIds
	this.inst.push(cn)
	return nil
}
