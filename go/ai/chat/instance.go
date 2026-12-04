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

// Package chat implements the chat instances (plan §4.3): each process owns a
// set of conversations and is their single writer. It hosts ChatShMsg
// (messages), ChatShCnv (conversation headers and the sidebar view) and
// ChatShSync (notification-sequence sync), all reached through the router.
package chat

import (
	"sync"
	"sync/atomic"

	aicommon "github.com/saichler/l8ai/go/ai/common"
	"github.com/saichler/l8ai/go/types/l8ai"
	"github.com/saichler/l8services/go/services/base"
	"github.com/saichler/l8types/go/ifs"
	"github.com/saichler/l8types/go/types/l8notify"
)

// Instance is one chat instance process. The three services share it.
type Instance struct {
	cfg  *aicommon.ChatConfig
	vnic ifs.IVNic
	pod  string // stable pod name, stored as ownerPod on the conversations this instance owns
	// msgArea is the ChatMsgDb service area of this instance: its replica
	// number. Its messages are saved and loaded only there, on the chat-orm
	// replica with the same number.
	msgArea byte

	mtx   sync.RWMutex
	convs map[string]*conversation // owned conversations by ID

	// conversations is the header store: the published header of every owned
	// conversation, each user's conversations, and the browsers' live
	// registrations on headers.
	conversations *conversationStore

	users  *aicommon.UserCache
	writer *writeBehind

	// messages is the message store, created with the instance: the owned
	// conversations' message windows and the browsers' subscriptions on them.
	// ChatShMsg (ChatMessageServiceHandler) serves it.
	messages *messageStore

	assignQueue chan string // conversations to load from chat-orm and own

	accepting atomic.Bool // false once a graceful shutdown starts
	running   atomic.Bool
}

func newInstance(cfg *aicommon.ChatConfig, vnic ifs.IVNic) *Instance {
	msgArea, err := aicommon.MessageArea(vnic.Resources())
	if err != nil {
		panic("chat: " + err.Error())
	}
	this := &Instance{cfg: cfg, vnic: vnic, pod: podName(), msgArea: msgArea, convs: make(map[string]*conversation)}
	this.conversations = newConversationStore(this)
	this.users = aicommon.NewUserCache(cfg.UserInfoCacheTTL)
	this.writer = newWriteBehind(this)
	this.messages = newMessageStore(this)
	this.assignQueue = make(chan string, assignQueueSize)
	this.accepting.Store(true)
	this.running.Store(true)
	return this
}

// readMessages reads messages from chat-orm with a GET to this instance's own
// ChatMsgDb area.
func (this *Instance) readMessages(query string) ([]interface{}, error) {
	return this.readMessagesIn(this.msgArea, query)
}

// readMessagesIn reads messages with a GET to one ChatMsgDb area. With no
// destination, the vnet sends it to the one provider of that area: the
// chat-orm replica with the same number.
func (this *Instance) readMessagesIn(area byte, query string) ([]interface{}, error) {
	resp := this.vnic.Request("", aicommon.ChatMsgDbService, area, ifs.GET, query, this.cfg.ReadTimeoutSeconds)
	return aicommon.ElementsOf(resp, aicommon.ChatMsgDbService)
}

// conversation returns an owned conversation, or nil.
func (this *Instance) conversation(conversationId string) *conversation {
	this.mtx.RLock()
	defer this.mtx.RUnlock()
	return this.convs[conversationId]
}

// owned returns a snapshot of the owned conversations.
func (this *Instance) owned() []*conversation {
	this.mtx.RLock()
	defer this.mtx.RUnlock()
	result := make([]*conversation, 0, len(this.convs))
	for _, c := range this.convs {
		result = append(result, c)
	}
	return result
}

// ownedBy returns the owned conversations the user is a member of. The caller
// checks the membership again under c.mtx, as it can change meanwhile.
func (this *Instance) ownedBy(userId string) []*conversation {
	ids := this.conversations.idsOf(userId)
	this.mtx.RLock()
	defer this.mtx.RUnlock()
	result := make([]*conversation, 0, len(ids))
	for _, id := range ids {
		if c := this.convs[id]; c != nil {
			result = append(result, c)
		}
	}
	return result
}

// loadOwnership takes a conversation whose header was read from chat-orm: its
// operational fields are rebuilt from its newest stored message first.
func (this *Instance) loadOwnership(header *l8ai.ChatConversation) (bool, error) {
	if this.conversation(header.ConversationId) != nil {
		return false, nil
	}
	if err := this.rebuildHeader(header); err != nil {
		return false, err
	}
	return this.takeOwnership(header)
}

// takeOwnership makes this instance the owner of the header's conversation.
// The conversation's message window is loaded first (one load path for the
// reclaim, an assignment and a rebalance), so a new message never starts the
// conversation without the history this instance can load. Messages are
// loaded from this instance's own area, so a conversation that moved here from
// another instance starts without its earlier messages; they stay in the
// previous owner's area and are not copied. The notification sequence starts at 1
// (plan §5.7) and the header is pushed, so a browser that followed the
// conversation from its previous owner resets. Returns false if the
// conversation is already owned here, and the error when its window cannot be
// loaded (it is then not owned).
func (this *Instance) takeOwnership(header *l8ai.ChatConversation) (bool, error) {
	if this.conversation(header.ConversationId) != nil {
		return false, nil
	}
	if err := this.messages.takeOver(header); err != nil {
		return false, err
	}
	this.mtx.Lock()
	if _, ok := this.convs[header.ConversationId]; ok {
		this.mtx.Unlock()
		return false, nil
	}
	c := newConversation(header)
	this.convs[header.ConversationId] = c
	this.mtx.Unlock()

	c.mtx.Lock()
	defer c.mtx.Unlock()
	c.header.NotifSeq = 0
	if c.header.AgentState == l8ai.ChatAgentState_CHAT_AGENT_STATE_RUNNING {
		// The previous owner's turn is not known here; the watchdog ends it.
		c.turn = &agentTurn{turnId: c.header.AgentTurnId, orphan: true}
	}
	this.publishHeader(c, headerNew)
	return true, nil
}

// headerChange says what changed in a header, and so whether chat-orm gets it.
type headerChange int

const (
	// headerNew: a conversation this instance just took; it is already in chat-orm
	// or queued there as a whole (writer.members).
	headerNew headerChange = iota
	// headerLive: only operational fields changed (a message, a turn, a read
	// position). They are never persisted, so nothing is queued for chat-orm.
	headerLive
	// headerPersist: a persisted field changed (title, LLM profile, summary,
	// owner); the header is queued for chat-orm.
	headerPersist
)

// publishHeader advances the notification sequence, stores the header in the
// header store and pushes it to the registered browsers. A change of a
// persisted field is also queued for chat-orm. The caller holds c.mtx.
func (this *Instance) publishHeader(c *conversation, change headerChange) {
	c.header.NotifSeq++
	h := cloneConversation(c.header)
	if change == headerPersist {
		this.writer.header(c.header.ConversationId)
	}
	c.retain(&notification{notifSeq: h.NotifSeq, header: h}, this.cfg.NotifRetain)
	if err := this.conversations.publish(h); err != nil {
		this.vnic.Resources().Logger().Error("chat: push of header ", c.header.ConversationId, ": ", err.Error())
	}
}

// push sends a browser notification to the web servers, as BaseService does.
func (this *Instance) push(cn *l8notify.L8NotificationSet) {
	if cn != nil {
		this.vnic.Multicast(base.WsServiceName, base.WsServiceArea, ifs.Action(cn.Type), cn)
	}
}

// isFrom reports whether the node is a participant of the given l8ai service.
func (this *Instance) isFrom(source, serviceName string) bool {
	return aicommon.IsParticipant(this.vnic.Resources(), serviceName, source)
}

// fromRouter is true for requests sent by a chat-router replica.
func (this *Instance) fromRouter(msg *ifs.Message) bool {
	return this.isFrom(msg.Source(), aicommon.ChatIdxService)
}

// fromAgent is true for requests sent by a ChatAgent instance (plan §7.1).
func (this *Instance) fromAgent(msg *ifs.Message) bool {
	return this.isFrom(msg.Source(), aicommon.ChatAgentService)
}
