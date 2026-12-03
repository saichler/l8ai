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

// Package orm activates the chat persistence services in chat-orm. Each
// chat-orm replica has its own database. Conversations, groups and statuses are
// saved on every replica (service area 81, multicast, no transaction); messages only on
// the replica with the same number as the chat replica that sent them (ChatMsgDb
// in service area = replica number).
package orm

import (
	"github.com/saichler/l8types/go/ifs"
)

// ActivateOrm activates the four chat ORM services against one database: the
// credentials are found by login, and the database is dbname. ChatMsgDb is
// activated in messageArea.
func ActivateOrm(creds, login, dbname string, messageArea byte, vnic ifs.IVNic) {
	activateChatMsgDb(creds, login, dbname, messageArea, vnic)
	activateChatCnvDb(creds, login, dbname, vnic)
	activateChatGrpDb(creds, login, dbname, vnic)
	activateChatStatDb(creds, login, dbname, vnic)
}
