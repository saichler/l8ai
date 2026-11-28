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
	"sort"
	"testing"
	"time"

	aicommon "github.com/saichler/l8ai/go/ai/common"
)

// The router samples at its 5s monitor tick and needs 5 samples, then the
// donors release (one write-behind flush plus a margin each).
const (
	rebalanceTimeout = 90 * time.Second
	quietPeriod      = 35 * time.Second // seven ticks: two full sample windows
)

// byOwned returns the instances ordered by how many conversations they own,
// most first.
func byOwned(owners map[string]string) []string {
	c := counts(owners)
	ids := chatIds()
	sort.SliceStable(ids, func(i, j int) bool { return c[ids[i]] > c[ids[j]] })
	return ids
}

// waitForMoves waits until conversations moved and the moves settled (every
// conversation has an owner again, and nothing changed for 5s), and returns
// the moves.
func waitForMoves(t *testing.T, before map[string]string) map[string]string {
	t.Helper()
	deadline := time.Now().Add(rebalanceTimeout)
	var last map[string]string
	stableSince := time.Time{}
	for time.Now().Before(deadline) {
		after := env.owners(sessionOp)
		now := moved(before, after)
		missing := false
		for conv := range before {
			if _, ok := after[conv]; !ok {
				missing = true
			}
		}
		if missing {
			stableSince = time.Now()
		} else if len(now) > 0 {
			if len(now) != len(last) {
				last, stableSince = now, time.Now()
			} else if time.Since(stableSince) > 5*time.Second {
				return now
			}
		}
		time.Sleep(time.Second)
	}
	if len(last) > 0 {
		return last
	}
	t.Fatal("no conversation moved")
	return nil
}

// expectNoMoves checks that no conversation moves for d.
func expectNoMoves(t *testing.T, d time.Duration) {
	t.Helper()
	before := env.owners(sessionOp)
	time.Sleep(d)
	if m := moved(before, env.owners(sessionOp)); len(m) > 0 {
		t.Fatalf("%d conversations moved", len(m))
	}
}

// seedConversations creates n direct conversations with a few messages each,
// so every instance owns some.
func seedConversations(t *testing.T, n int) []string {
	convs := make([]string, 0, n)
	for i := 0; i < n; i++ {
		_, _, conv := newDM(t)
		sendN(t, sessionOp, conv, "seed", 3)
		convs = append(convs, conv)
	}
	time.Sleep(2 * time.Second) // idle longer than RebalanceIdle
	return convs
}

func loadsOf(ids []string, mems []uint64, cpus []float64) map[string]load {
	loads := make(map[string]load)
	for i, id := range ids {
		loads[id] = load{mem: mems[i] * mb, cpu: cpus[i]}
	}
	return loads
}

// Below the noise floor nothing moves: two instances carry everything but
// are close, the others are lighter by less than 500MB.
func TestRebalanceBelowNoiseFloor(t *testing.T) {
	seedConversations(t, 10)
	env.injectLoads(loadsOf(chatIds(), []uint64{150, 160, 40, 40, 40}, []float64{0.5, 0.6, 0.1, 0.1, 0.1}))
	defer env.injectLoads(evenLoads())
	expectNoMoves(t, quietPeriod)
}

// Balanced instances with large usage: the 2x ratio is not met.
func TestRebalanceBalanced(t *testing.T) {
	env.injectLoads(loadsOf(chatIds(), []uint64{3000, 2600, 2800, 2900, 2700}, []float64{40, 35, 38, 37, 36}))
	defer env.injectLoads(evenLoads())
	expectNoMoves(t, quietPeriod)
}

// The imbalance must hold in every sample: heavy for fewer than 5 samples,
// then even, moves nothing.
func TestRebalanceNeedsEverySample(t *testing.T) {
	ids := chatIds()
	env.injectLoads(loadsOf(ids, []uint64{1024, 200, 200, 200, 200}, []float64{5, 5, 5, 5, 5}))
	before := env.owners(sessionOp)
	time.Sleep(17 * time.Second) // at most four 5s ticks
	env.injectLoads(evenLoads())
	time.Sleep(20 * time.Second)
	if m := moved(before, env.owners(sessionOp)); len(m) > 0 {
		t.Fatalf("%d conversations moved on an imbalance shorter than the sample window", len(m))
	}
}

// One heavy instance: it releases its excess share (the router's rule) to
// the others, never its active conversation; a moved conversation keeps its
// history and seq, takes new messages, and its subscriber still gets pushes.
func TestRebalanceOneHeavyInstance(t *testing.T) {
	convs := seedConversations(t, 10)
	before := env.owners(sessionOp)
	// The heavy instance: the one owning most of the new conversations, so one
	// of them can be its active conversation.
	mine := make(map[string]string)
	for _, conv := range convs {
		mine[conv] = before[conv]
	}
	heavy := byOwned(mine)[0]
	var active string
	for _, conv := range convs {
		if before[conv] == heavy {
			active = conv
		}
	}
	// Subscribe operator2 to every conversation it is in (a read also marks
	// it used; all are idle again before the move).
	subscribed := make(map[string]bool)
	for conv := range before {
		if !failed(env.register(msgQuery(conv, "", "limit 10 page 0"), sessionOp2, "rb-"+conv)) {
			subscribed[conv] = true
		}
	}
	time.Sleep(2 * time.Second)
	stop := make(chan bool)
	stopped := false
	defer func() {
		if !stopped {
			close(stop)
		}
	}()
	go func() { // the active conversation stays in use
		for {
			select {
			case <-stop:
				return
			default:
				env.send(sessionOp, active, "active")
				time.Sleep(300 * time.Millisecond)
			}
		}
	}()
	ids := chatIds()
	loads := make(map[string]load)
	mems := make([]float64, 0, len(ids))
	for _, id := range ids {
		l := load{mem: 200 * mb, cpu: 5}
		if id == heavy {
			l.mem = 1024 * mb
		}
		loads[id] = l
		mems = append(mems, float64(l.mem))
	}
	env.injectLoads(loads)
	defer env.injectLoads(evenLoads())
	moves := waitForMoves(t, before)
	env.injectLoads(evenLoads())
	close(stop)
	stopped = true

	owned := counts(before)[heavy]
	want := expectedShare(float64(1024*mb), mems, owned, aicommon.DefaultRebalanceBatch)
	if want > owned-1 {
		want = owned - 1 // the active conversation is not idle
	}
	if len(moves) != want {
		t.Fatalf("the heavy instance released %d of its %d conversations, expected %d", len(moves), owned, want)
	}
	for conv, to := range moves {
		if before[conv] != heavy || to == heavy {
			t.Fatalf("conversation %s moved from %s to %s, expected from the heavy instance to another", conv, before[conv], to)
		}
	}
	if env.owners(sessionOp)[active] != heavy {
		t.Fatal("the active conversation was moved")
	}
	for conv := range moves {
		if !subscribed[conv] {
			continue
		}
		page := messages(env.read(aicommon.ChatMsgService, msgQuery(conv, "", "limit 0 page 0"), sessionOp2))
		if len(page) == 0 || page[0].Seq != 1 || page[len(page)-1].Seq != int64(len(page)) {
			t.Fatalf("moved conversation %s: history %v", conv, seqsOf(page))
		}
		id, resp := env.send(sessionOp, conv, "after the move")
		if failed(resp) {
			t.Fatalf("moved conversation %s takes no message: %v", conv, errOf(resp))
		}
		next := messages(env.read(aicommon.ChatMsgService, msgQuery(conv, "", "limit 1 page 0"), sessionOp2))
		if len(next) != 1 || next[0].MessageId != id || next[0].Seq != int64(len(page))+1 {
			t.Fatalf("moved conversation %s: the new message is %v, expected seq %d", conv, seqsOf(next), len(page)+1)
		}
		pushed := false
		for i := 0; i < 50 && !pushed; i++ {
			for _, set := range pushesFor(id) {
				pushed = pushed || set.AaaIds[sessionOp2]
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !pushed {
			t.Fatalf("moved conversation %s: the subscriber got no push", conv)
		}
		return // one moved conversation is enough for these checks
	}
	t.Fatal("no moved conversation had a subscriber to check")
}

// New replicas: the three loaded instances release to the two light ones,
// each its own share.
func TestRebalanceNewReplicas(t *testing.T) {
	seedConversations(t, 10)
	time.Sleep(quietPeriod) // the previous move's samples are cleared; collect new ones
	before := env.owners(sessionOp)
	ids := byOwned(before)
	memsMB := []uint64{3000, 3100, 2900, 300, 250}
	loads := loadsOf(ids, memsMB, []float64{10, 10, 10, 10, 10}) // memory alone, as the share is checked on it
	all := make([]float64, len(memsMB))
	for i, m := range memsMB {
		all[i] = float64(m * mb)
	}
	env.injectLoads(loads)
	defer env.injectLoads(evenLoads())
	moves := waitForMoves(t, before)
	env.injectLoads(evenLoads())
	heavy := map[string]bool{ids[0]: true, ids[1]: true, ids[2]: true}
	released := make(map[string]int)
	for conv, to := range moves {
		if heavy[to] || !heavy[before[conv]] {
			t.Fatalf("conversation %s moved from %s to %s, expected from a loaded instance to a light one", conv, before[conv], to)
		}
		released[before[conv]]++
	}
	c := counts(before)
	for i := 0; i < 3; i++ {
		want := expectedShare(all[i], all, c[ids[i]], aicommon.DefaultRebalanceBatch)
		if released[ids[i]] != want {
			t.Fatalf("loaded instance %d released %d of %d, expected %d", i, released[ids[i]], c[ids[i]], want)
		}
	}
}

// CPU alone: one instance at 60% while the others are near 10%, memory even.
func TestRebalanceCpu(t *testing.T) {
	time.Sleep(quietPeriod)
	before := env.owners(sessionOp)
	ids := byOwned(before)
	cpus := []float64{60, 10, 12, 10, 11}
	env.injectLoads(loadsOf(ids, []uint64{500, 500, 480, 500, 490}, cpus))
	defer env.injectLoads(evenLoads())
	moves := waitForMoves(t, before)
	env.injectLoads(evenLoads())
	for conv, to := range moves {
		if before[conv] != ids[0] || to == ids[0] {
			t.Fatalf("conversation %s moved from %s to %s, expected from the CPU-loaded instance", conv, before[conv], to)
		}
	}
	want := expectedShare(60, cpus, counts(before)[ids[0]], aicommon.DefaultRebalanceBatch)
	if len(moves) != want {
		t.Fatalf("the CPU-loaded instance released %d, expected %d", len(moves), want)
	}
}
