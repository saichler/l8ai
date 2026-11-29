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

package tests

import (
	"testing"
	"time"

	aicommon "github.com/saichler/l8ai/go/ai/common"
)

// Conversation ownership across chat instances, with real events only.
//
// The rebalance decision (ratio, noise floor, samples, share) needs instances
// whose memory and CPU really differ. The chat instances of these tests share
// one process and report the same stats, so the decision is verified on KIND
// with real load sent through the API (compliance plan, Phase 8), not here.

// testLostGrace is how long a missing instance keeps its conversations.
const testLostGrace = 3 * time.Second

// The lost instance: the last chat node, which no other test uses alone.
func lostNode() int { return len(chatNodes) - 1 }

// A chat instance whose node goes away (not a graceful restart: nothing
// reclaims its conversations) loses them after LostGrace. The others load
// each one from chat-orm with its full history and seq; it takes new messages
// and its subscriber still gets the push.
func TestChatInstanceLost(t *testing.T) {
	lost := uuidOf(chatNodes[lostNode()])
	// New conversations go to the least-loaded instance: create them until
	// the lost instance owns three.
	mine := make([]string, 0, 3)
	for i := 0; i < 40 && len(mine) < 3; i++ {
		_, _, conv := newDM(t)
		sendN(t, sessionOp, conv, "before", 4)
		if env.owners(sessionOp)[conv] == lost {
			mine = append(mine, conv)
		}
	}
	if len(mine) < 3 {
		t.Fatalf("the instance to lose owns %d new conversations, expected 3", len(mine))
	}
	for _, conv := range mine {
		if failed(env.register(msgQuery(conv, "", "limit 10 page 0"), sessionOp2, "lost-"+conv)) {
			t.Fatalf("subscribe to %s", conv)
		}
	}
	before := env.owners(sessionOp)
	// The write-behind flushes every second; a crash loses at most that much
	// (accepted, plan §5.4), so the node goes away after a flush.
	time.Sleep(2 * time.Second)
	chatNodes[lostNode()].Shutdown()

	deadline := time.Now().Add(testLostGrace + 30*time.Second)
	for time.Now().Before(deadline) {
		after := env.owners(sessionOp)
		if counts(after)[lost] == 0 && len(moved(before, after)) >= counts(before)[lost] {
			break
		}
		time.Sleep(time.Second)
	}
	after := env.owners(sessionOp)
	if n := counts(after)[lost]; n != 0 {
		t.Fatalf("the lost instance still owns %d conversations", n)
	}
	for conv, owner := range before {
		if owner == lost && (after[conv] == "" || after[conv] == lost) {
			t.Fatalf("conversation %s of the lost instance has no new owner", conv)
		}
		if owner != lost && after[conv] != owner {
			t.Fatalf("conversation %s moved from the live instance %s to %s", conv, owner, after[conv])
		}
	}
	for _, conv := range mine {
		page := messages(env.read(aicommon.ChatMsgService, msgQuery(conv, "", "limit 0 page 0"), sessionOp2))
		if len(page) != 4 || page[0].Seq != 1 || page[3].Seq != 4 {
			t.Fatalf("conversation %s after the loss: history %v, expected seq 1..4", conv, seqsOf(page))
		}
		id, resp := env.send(sessionOp, conv, "after the loss")
		if failed(resp) {
			t.Fatalf("conversation %s takes no message after the loss: %v", conv, errOf(resp))
		}
		next := messages(env.read(aicommon.ChatMsgService, msgQuery(conv, "", "limit 1 page 0"), sessionOp2))
		if len(next) != 1 || next[0].MessageId != id || next[0].Seq != 5 {
			t.Fatalf("conversation %s: the new message is %v, expected seq 5", conv, seqsOf(next))
		}
		pushed := false
		for i := 0; i < 50 && !pushed; i++ {
			for _, set := range pushesFor(id) {
				pushed = pushed || set.AaaIds[sessionOp2]
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !pushed {
			t.Fatalf("conversation %s: the subscriber got no push after the loss", conv)
		}
	}
}

// Uneven conversation counts alone never move anything: after the loss the
// instances own different numbers of conversations, and their real loads
// (one process) are the same.
func TestRebalanceUnevenCountsMoveNothing(t *testing.T) {
	before := env.owners(sessionOp)
	c := counts(before)
	low, high := -1, 0
	for i, nic := range chatNodes {
		if i == lostNode() {
			continue
		}
		n := c[uuidOf(nic)]
		if low < 0 || n < low {
			low = n
		}
		if n > high {
			high = n
		}
	}
	if high-low < 2 {
		t.Fatalf("the counts are not uneven (%d..%d); the check would prove nothing", low, high)
	}
	// Two full sample windows of the router's 5s monitor.
	time.Sleep(35 * time.Second)
	if m := moved(before, env.owners(sessionOp)); len(m) > 0 {
		t.Fatalf("%d conversations moved on uneven counts with equal loads", len(m))
	}
}
