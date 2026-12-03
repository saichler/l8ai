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
// PUT replaces an element, so it always carries the full one; a partial
// element is an update, so it is a PATCH:
//   - PUT, the full conversation with its members: at once when it is new or
//     its member list changed, and MembersFlushInterval after the first unsaved
//     change, as the members' read positions change with every message.
//   - PATCH, the header without its members: every other change. PATCH changes
//     only existing rows and skips empty fields (e.g. a cleared AgentTurnId,
//     which is used only while AgentState is RUNNING); the next PUT writes them.
//
// A crash loses at most MembersFlushInterval of the read positions.
type writeBehind struct {
	inst     *Instance
	interval time.Duration // the aggregators' flush interval
	messages *aggregator.Aggregator
	headers  *aggregator.Aggregator

	mtx     sync.Mutex
	dirty   map[string]bool      // changed headers; true: PUT the full conversation now
	pending map[string]time.Time // first change whose read positions are not written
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
		pending:  make(map[string]time.Time),
	}
}

// message queues a new message for chat-orm. It is sent to this instance's
// ChatMsgDb area, which only the chat-orm replica with the same number provides.
// The service is transactional, so the replica that receives it starts the
// transaction; no leader method is needed.
func (this *writeBehind) message(m *l8ai.ChatMessage) {
	this.messages.AddElement(cloneMessage(m), ifs.Multicast, "", aicommon.ChatMsgDbService, this.inst.msgArea, ifs.POST)
}

// header marks a conversation's header as changed, and its read positions as
// possibly changed.
func (this *writeBehind) header(conversationId string) {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	this.dirty[conversationId] = this.dirty[conversationId] // keeps a PUT already due
	if _, ok := this.pending[conversationId]; !ok {
		this.pending[conversationId] = time.Now()
	}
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
// PUT in full: marked by members(), or whose read positions have
// waited MembersFlushInterval (all of the waiting ones when all is true).
func (this *writeBehind) takeDirty(all bool) map[string]bool {
	this.mtx.Lock()
	defer this.mtx.Unlock()
	ids := this.dirty
	this.dirty = make(map[string]bool)
	now := time.Now()
	for id, since := range this.pending {
		if all || now.Sub(since) >= this.inst.cfg.MembersFlushInterval {
			ids[id] = true
		}
	}
	for id, full := range ids {
		if full {
			delete(this.pending, id)
		}
	}
	return ids
}

// queueDirtyHeaders moves the latest header of every conversation to write to
// the header aggregator: a PUT of the full conversation, or a PATCH of the
// header without its members. all also writes every read position that is
// still waiting.
func (this *writeBehind) queueDirtyHeaders(all bool) {
	for id, full := range this.takeDirty(all) {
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
		this.headers.AddElement(h, ifs.Multicast, "", aicommon.ChatCnvDbService, aicommon.ServiceArea, action)
	}
}

// run queues the dirty headers every flush interval until the instance stops.
func (this *writeBehind) run() {
	ticker := time.NewTicker(this.inst.cfg.FlushInterval)
	defer ticker.Stop()
	for this.inst.running.Load() {
		<-ticker.C
		this.queueDirtyHeaders(false)
	}
}

// drain queues the remaining headers and read positions, and waits for both aggregators to send
// what they hold. The aggregator flushes on its own timer, so waiting one
// flush interval (plus a margin) lets that flush happen before shutdown.
func (this *writeBehind) drain() {
	this.queueDirtyHeaders(true)
	time.Sleep(this.interval + 500*time.Millisecond)
	this.messages.Shutdown()
	this.headers.Shutdown()
}
