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
	"strconv"
	"sync"

	aicommon "github.com/saichler/l8ai/go/ai/common"
	"github.com/saichler/l8ai/go/types/l8ai"
)

// The fields of a conversation that change with every message or turn are
// operational (proto/l8ai.proto): chat-orm never stores them. A header loaded
// from chat-orm (reclaim, assignment, rebalance) gets them back here, from the
// conversation's newest stored message, before this instance owns it.

// newestMessage returns the conversation's message with the highest seq over
// every ChatMsgDb area, or nil when it has none. A conversation that moved
// keeps its earlier messages in the area of the instance that wrote them, so
// every area that a live chat-orm replica provides is asked. An area that does
// not answer is an error: taking the conversation without it could number a
// new message with a seq that is already used.
func (this *Instance) newestMessage(conversationId string) (*l8ai.ChatMessage, error) {
	query := "select * from ChatMessage where conversationId=" + conversationId +
		" sort-by seq descending limit 1 page 0"
	areas := aicommon.MessageAreas(this.vnic.Resources())
	if !hasArea(areas, this.msgArea) {
		areas = append(areas, this.msgArea)
	}
	var mtx sync.Mutex
	var newest *l8ai.ChatMessage
	var failed error
	var wg sync.WaitGroup
	for _, area := range areas {
		wg.Add(1)
		go func(area byte) {
			defer wg.Done()
			elems, err := this.readMessagesIn(area, query)
			mtx.Lock()
			defer mtx.Unlock()
			if err != nil {
				failed = errors.New("chat: newest message of " + conversationId + " in area " +
					strconv.Itoa(int(area)) + ": " + err.Error())
				return
			}
			for _, e := range elems {
				m, ok := e.(*l8ai.ChatMessage)
				if ok && m != nil && m.ConversationId == conversationId && (newest == nil || m.Seq > newest.Seq) {
					newest = m
				}
			}
		}(area)
	}
	wg.Wait()
	if failed != nil {
		return nil, failed
	}
	return newest, nil
}

// rebuildHeader sets the operational fields of a header read from chat-orm.
func (this *Instance) rebuildHeader(h *l8ai.ChatConversation) error {
	newest, err := this.newestMessage(h.ConversationId)
	if err != nil {
		return err
	}
	applyNewest(h, newest)
	return nil
}

// applyNewest sets a loaded header's operational fields from its newest
// stored message (nil: no messages):
//   - last seq, last message time and preview come from that message;
//   - every member has read up to it (read positions are not stored);
//   - a Tanto conversation whose newest message is a user's unanswered text was
//     interrupted mid-turn: it gets an orphan turn, which the watchdog ends with
//     the SYSTEM message. Its turn ID is derived from that message, so loading
//     the same state again does not post a second one.
func applyNewest(h *l8ai.ChatConversation, newest *l8ai.ChatMessage) {
	h.LastSeq, h.LastMessageAt, h.LastPreview = 0, h.CreatedAt, ""
	if newest != nil {
		h.LastSeq, h.LastMessageAt, h.LastPreview = newest.Seq, newest.SentAt, preview(newest)
	}
	for _, m := range h.Members {
		if m != nil {
			m.LastReadSeq = h.LastSeq
		}
	}
	h.NotifSeq, h.ExpectedSummaryUpToSeq = 0, 0
	h.AgentState, h.AgentTurnId = l8ai.ChatAgentState_CHAT_AGENT_STATE_UNSPECIFIED, ""
	if h.PeerKind != l8ai.ChatPeerKind_CHAT_PEER_KIND_AGENT {
		return
	}
	h.AgentState = l8ai.ChatAgentState_CHAT_AGENT_STATE_IDLE
	if newest != nil && newest.Kind == l8ai.ChatMessageKind_CHAT_MESSAGE_KIND_TEXT && newest.SenderId != aicommon.TantoUserId {
		h.AgentState = l8ai.ChatAgentState_CHAT_AGENT_STATE_RUNNING
		h.AgentTurnId = aicommon.DeterministicID("orphan|" + newest.MessageId)
	}
}

// stored reports whether chat-orm holds the conversation's messages up to its
// header's last seq, so that another owner rebuilds the same last seq.
func (this *Instance) stored(c *conversation) (bool, error) {
	c.mtx.Lock()
	id, lastSeq := c.header.ConversationId, c.header.LastSeq
	c.mtx.Unlock()
	if lastSeq == 0 {
		return true, nil
	}
	newest, err := this.newestMessage(id)
	if err != nil {
		return false, err
	}
	return newest != nil && newest.Seq >= lastSeq, nil
}

func hasArea(areas []byte, area byte) bool {
	for _, a := range areas {
		if a == area {
			return true
		}
	}
	return false
}
