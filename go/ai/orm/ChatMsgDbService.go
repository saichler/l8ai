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

package orm

import (
	aicommon "github.com/saichler/l8ai/go/ai/common"
	"github.com/saichler/l8ai/go/types/l8ai"
	l8c "github.com/saichler/l8common/go/common"
	"github.com/saichler/l8types/go/ifs"
)

// activateChatMsgDb activates ChatMsgDb in the service area of this chat-orm
// replica (aicommon.MessageArea): each replica saves only the messages of the
// chat replica with the same number.
func activateChatMsgDb(creds, login, dbname string, area byte, vnic ifs.IVNic) {
	sla := l8c.NewOrmSLA(aicommon.ChatMsgDbService, area, "MessageId", newChatMsgDbCallback(),
		&l8ai.ChatMessage{}, &l8ai.ChatMessageList{})
	sla.SetReplicationCount(1)
	// Messages are read by conversation; without the index each read scans the table.
	sla.SetNonUniqueKeys("ConversationId")
	// No service group: a grouped service shares one leader and one set of
	// participants across all its areas, so a save to this area would be
	// committed on every chat-orm replica. Without a group, this replica is the
	// only participant and the leader of its area. NewOrmSLA sets the shared
	// L8SG group, so it is cleared here.
	sla.SetServiceGroup("")
	l8c.ActivateServiceNoCacheDb(sla, creds, login, dbname, vnic)
}
