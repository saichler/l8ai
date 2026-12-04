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
	"time"

	aicommon "github.com/saichler/l8ai/go/ai/common"
	"github.com/saichler/l8ai/go/types/l8ai"
	"github.com/saichler/l8types/go/ifs"
	"github.com/saichler/l8utils/go/utils/aggregator"
)

// writeBehind persists the owner's writes to chat-orm (plan §5.4). Messages
// and headers use separate aggregators, so each flush sends one batch per
// service. Header writes are coalesced: a conversation is marked dirty and its
// latest header is queued once per flush interval, however often it changed.
//
// Only persisted fields are written. The fields that change with every message
// or turn (last seq, last message time, preview, read positions, agent state)
// are operational: they are never written, and a conversation loaded from
// chat-orm gets them rebuilt from its newest message (rebuildHeader).
//
// PUT replaces an element, so it always carries the full one; a partial
// element is an update, so it is a PATCH:
//   - PUT, the full conversation with its members: when it is new or its
//     member list changed.
//   - PATCH, the header without its members: a change of a persisted field
//     (title, LLM profile, summary, owner).
const (
	storedChecks  = 3                // release: reads that the last messages are stored
	drainCheckFor = 10 * time.Second // shutdown: how long the stored check may take
)

type writeBehind struct {
	inst     *Instance
	interval time.Duration // the aggregators' flush interval
	messages *aggregator.Aggregator
	headers  *aggregator.Aggregator

	mtx    sync.Mutex
	dirty  map[string]bool      // changed headers; true: PUT the full conversation
	recent map[string]time.Time // conversations with a message queued lately, for drain
}

func newWriteBehind(inst *Instance) *writeBehind {
	cfg := inst.cfg
	interval := int64(cfg.FlushInterval / time.Second)
	if interval < 1 {
		interval = 1
	}
	timeout := int64(cfg.ReadTimeoutSeconds)
	return &writeBehind{
		inst:     inst,
		interval: time.Duration(interval) * time.Second,
		messages: aggregator.NewAggregator(inst.vnic, interval, cfg.FlushMaxItems, timeout),
		headers:  aggregator.NewAggregator(inst.vnic, interval, cfg.FlushMaxItems, timeout),
		dirty:    make(map[string]bool),
		recent:   make(map[string]time.Time),
	}
}

// message queues a new message for chat-orm. It is sent to this instance's
// ChatMsgDb area, which only the chat-orm replica with the same number provides.
// The service is transactional, so the replica that receives it starts the
// transaction; no leader method is needed.
func (this *writeBehind) message(m *l8ai.ChatMessage) {
	this.mtx.Lock()
	this.recent[m.ConversationId] = time.Now()
	this.mtx.Unlock()
	this.messages.AddElement(cloneMessage(m), ifs.Multicast, "", aicommon.ChatMsgDbService, this.inst.msgArea, ifs.POST)
}

// header marks a conversation's header as changed (a persisted field).
func (this *writeBehind) header(conversationId string) {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	this.dirty[conversationId] = this.dirty[conversationId] // keeps a PUT already due
}

// members marks a conversation's header as changed together with its member
// list (a new conversation, members added or removed): the full conversation is
// PUT with the next flush.
func (this *writeBehind) members(conversationId string) {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	this.dirty[conversationId] = true
}

// takeDirty returns the conversations to write now, with true for the ones to
// PUT in full.
func (this *writeBehind) takeDirty() map[string]bool {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	ids := this.dirty
	this.dirty = make(map[string]bool)
	return ids
}

// takeRecent returns the conversations that got a message queued within the
// last since, and forgets the older ones.
func (this *writeBehind) takeRecent(since time.Duration) []string {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	ids := make([]string, 0)
	for id, at := range this.recent {
		if time.Since(at) <= since {
			ids = append(ids, id)
		} else {
			delete(this.recent, id)
		}
	}
	return ids
}

// queueDirtyHeaders moves the latest header of every conversation to write to
// the header aggregator: a PUT of the full conversation, or a PATCH of the
// header without its members.
func (this *writeBehind) queueDirtyHeaders() {
	for id, full := range this.takeDirty() {
		c := this.inst.conversation(id)
		if c == nil {
			continue
		}
		c.mtx.Lock()
		h := cloneConversation(c.header)
		c.mtx.Unlock()
		action := ifs.PUT
		if !full {
			action = ifs.PATCH
			h.Members = nil
		}
		this.headers.AddElement(h, ifs.Leader, "", aicommon.ChatCnvDbService, aicommon.ServiceArea, action)
	}
}

// run queues the dirty headers every flush interval until the instance stops.
func (this *writeBehind) run() {
	ticker := time.NewTicker(this.inst.cfg.FlushInterval)
	defer ticker.Stop()
	for this.inst.running.Load() {
		<-ticker.C
		this.queueDirtyHeaders()
	}
}

// drain queues the remaining headers, and waits for both aggregators to send
// what they hold. The aggregator flushes on its own timer, so waiting one
// flush interval (plus a margin) lets that flush happen before shutdown. Then
// it checks, for up to drainCheckFor, that chat-orm holds the last messages of
// the conversations written to lately: the restarted pod rebuilds each
// conversation's last seq from them.
func (this *writeBehind) drain() {
	this.queueDirtyHeaders()
	time.Sleep(this.interval + 500*time.Millisecond)
	this.messages.Shutdown()
	this.headers.Shutdown()
	waiting := this.takeRecent(3*this.interval + 2*time.Second)
	deadline := time.Now().Add(drainCheckFor)
	for len(waiting) > 0 && time.Now().Before(deadline) {
		next := make([]string, 0)
		for _, id := range waiting {
			c := this.inst.conversation(id)
			if c == nil {
				continue
			}
			if ok, _ := this.inst.stored(c); !ok {
				next = append(next, id)
			}
		}
		waiting = next
		if len(waiting) > 0 {
			time.Sleep(this.interval)
		}
	}
	if len(waiting) > 0 {
		this.inst.vnic.Resources().Logger().Error("chat: shutdown: the last messages of ", len(waiting),
			" conversations are not in chat-orm")
	}
}
