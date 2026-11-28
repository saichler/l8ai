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
	"math"
	"sync"
	"time"

	"github.com/saichler/l8ai/go/ai/chat"
	aicommon "github.com/saichler/l8ai/go/ai/common"
	"github.com/saichler/l8ai/go/types/l8ai"
	"github.com/saichler/l8bus/go/overlay/health"
	"github.com/saichler/l8types/go/ifs"
	"github.com/saichler/l8types/go/types/l8api"
	"github.com/saichler/l8types/go/types/l8health"
	"google.golang.org/protobuf/proto"
)

// chatNodes are the nodes of every chat instance, env.chat first.
var chatNodes []ifs.IVNic

// startMoreChats starts more chat instances, for the rebalance tests.
func (this *chatEnv) startMoreChats(cfg *aicommon.ChatConfig) {
	chatNodes = []ifs.IVNic{this.chat}
	for _, n := range [][2]int{{1, 3}, {1, 4}, {2, 4}, {3, 4}} {
		nic := topo.VnicByVnetNum(n[0], n[1])
		chat.ActivateChat(cfg, nic)
		chatNodes = append(chatNodes, nic)
	}
}

// chatIds returns the UUIDs of the chat instances.
func chatIds() []string {
	ids := make([]string, len(chatNodes))
	for i, nic := range chatNodes {
		ids[i] = nic.Resources().SysConfig().LocalUuid
	}
	return ids
}

// load is an instance's injected health: Go heap and CPU percentage.
type load struct {
	mem uint64
	cpu float64
}

const mb = uint64(1 << 20)

// The stats injector rewrites the chat instances' health records on the
// router's node every 100ms, so the router samples the scenario's load (the
// instances share one process, so their real stats are equal).
var injector = struct {
	mtx     sync.Mutex
	loads   map[string]load
	running bool
}{}

func (this *chatEnv) injectLoads(loads map[string]load) {
	injector.mtx.Lock()
	injector.loads = loads
	start := !injector.running
	injector.running = true
	injector.mtx.Unlock()
	if start {
		go this.injectLoop()
	}
}

func (this *chatEnv) injectLoop() {
	r := this.router.Resources()
	for {
		injector.mtx.Lock()
		loads := injector.loads
		injector.mtx.Unlock()
		for id, l := range loads {
			h := health.HealthOf(id, r)
			if h == nil {
				continue
			}
			c := proto.Clone(h).(*l8health.L8Health)
			if c.Stats == nil {
				c.Stats = &l8health.L8HealthStats{}
			}
			c.Stats.MemoryUsage, c.Stats.CpuUsage = l.mem, l.cpu
			this.router.LocalRequest(health.ServiceName, health.ServiceArea(r), ifs.PUT, c, 5)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// evenLoads gives every instance the same load: nothing to move.
func evenLoads() map[string]load {
	loads := make(map[string]load)
	for _, id := range chatIds() {
		loads[id] = load{mem: 300 * mb, cpu: 5}
	}
	return loads
}

// owners returns the owner instance of every conversation, from the router's
// index.
func (this *chatEnv) owners(aaaId string) map[string]string {
	resp := this.client.ProximityRequest(aicommon.ChatIdxService, aicommon.ServiceArea, ifs.GET,
		&l8api.L8Query{Text: "select * from ChatConvIndex", AaaId: aaaId}, requestTimeout, aaaId)
	result := make(map[string]string)
	if failed(resp) {
		return result
	}
	for _, e := range resp.Elements() {
		if row, ok := e.(*l8ai.ChatConvIndex); ok && row != nil {
			result[row.ConversationId] = row.OwnerUuid
		}
	}
	return result
}

// counts returns how many conversations each instance owns.
func counts(owners map[string]string) map[string]int {
	result := make(map[string]int)
	for _, owner := range owners {
		result[owner]++
	}
	return result
}

// moved returns the conversations whose owner changed, with the new owner.
func moved(before, after map[string]string) map[string]string {
	result := make(map[string]string)
	for conv, owner := range before {
		if now, ok := after[conv]; ok && now != owner {
			result[conv] = now
		}
	}
	return result
}

// expectedShare is what a donor releases (the router's rule): the share of
// its conversations by which its load is above the average of all instances,
// rounded, at least one and at most the batch.
func expectedShare(donor float64, all []float64, owned, batch int) int {
	sum := 0.0
	for _, v := range all {
		sum += v
	}
	avg := sum / float64(len(all))
	n := int(math.Round((donor - avg) / donor * float64(owned)))
	if n < 1 {
		n = 1
	}
	if n > batch {
		n = batch
	}
	return n
}
