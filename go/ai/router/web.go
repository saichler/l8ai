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

package router

import (
	aicommon "github.com/saichler/l8ai/go/ai/common"
	"github.com/saichler/l8types/go/ifs"
	"github.com/saichler/l8web/go/web/server"
)

// RouteWebToNearest makes the web server send the public chat services to the
// nearest chat-router replica instead of the leader. Every replica holds the
// whole index (ChatIdx DCache) and routes any read or write itself; only a new
// conversation needs the leader, and a replica forwards that one on its own
// (forwardTarget). Call it in the web server process, before it starts.
func RouteWebToNearest() {
	for _, name := range []string{aicommon.ChatMsgService, aicommon.ChatConvService,
		aicommon.ChatPeerService, aicommon.ChatSyncService} {
		server.SetServiceMethod(name, aicommon.ServiceArea, ifs.M_Proximity)
	}
}
