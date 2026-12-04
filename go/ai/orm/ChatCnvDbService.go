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

func activateChatCnvDb(creds, login, dbname string, vnic ifs.IVNic) {
	sla := l8c.NewOrmSLA(aicommon.ChatCnvDbService, aicommon.ServiceArea, "ConversationId", newChatCnvDbCallback(),
		&l8ai.ChatConversation{}, &l8ai.ChatConversationList{})
	sla.SetReplicationCount(1)
	// A conversation is read by its ID; without the index each read scans the table.
	sla.SetNonUniqueKeys("ConversationId")
	// NewOrmSLA puts every ORM service in the shared L8SG group, whose leader may
	// be another project's ORM node; leader requests to chat-orm must reach it.
	sla.SetServiceGroup(aicommon.ChatOrmGroup)
	l8c.ActivateServiceNoCacheDb(sla, creds, login, dbname, vnic)
}
