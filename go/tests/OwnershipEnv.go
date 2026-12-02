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
	"github.com/saichler/l8ai/go/ai/chat"
	aicommon "github.com/saichler/l8ai/go/ai/common"
	"github.com/saichler/l8ai/go/types/l8ai"
	"github.com/saichler/l8types/go/ifs"
	"github.com/saichler/l8types/go/types/l8api"
)

// chatNodes are the nodes of every chat instance, env.chat first.
var chatNodes []ifs.IVNic

// startMoreChats starts more chat instances, for the ownership tests.
func (this *chatEnv) startMoreChats(cfg *aicommon.ChatConfig) {
	chatNodes = []ifs.IVNic{this.chat}
	for _, n := range [][2]int{{1, 3}, {1, 4}, {2, 4}, {3, 4}} {
		nic := topo.VnicByVnetNum(n[0], n[1])
		setTestReplica(nic)
		chat.ActivateChat(cfg, nic)
		chatNodes = append(chatNodes, nic)
	}
}

// uuidOf returns a node's UUID.
func uuidOf(nic ifs.IVNic) string {
	return nic.Resources().SysConfig().LocalUuid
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
