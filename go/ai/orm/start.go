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
	"fmt"
	"os/exec"
	"time"

	aicommon "github.com/saichler/l8ai/go/ai/common"
	"github.com/saichler/l8types/go/ifs"
)

// StartReplica starts this chat-orm replica: it starts Postgres with the
// replica's own database, <ChatStoreConfig.Name>_<NN>, and activates the four
// services on it. The credentials are found by ChatStoreConfig.Name, so all the
// replicas use the same login. The replica number must already be set
// (health.SetReplicaFromHostname).
func StartReplica(nic ifs.IVNic) {
	chatStore := nic.Resources().SysConfig().ChatStoreConfig
	if chatStore == nil || chatStore.Name == "" {
		panic("the system config has no ChatStoreConfig")
	}
	area, err := aicommon.MessageArea(nic.Resources())
	if err != nil {
		panic(err.Error())
	}
	dbname := aicommon.ReplicaDbName(chatStore.Name, area)
	startPostgres(chatStore.Type, chatStore.Name, dbname, nic)
	ActivateOrm(chatStore.Type, chatStore.Name, dbname, area, nic)
}

// startPostgres starts the pod's Postgres with the database dbname, using the
// credentials found by login.
func startPostgres(creds, login, dbname string, nic ifs.IVNic) {
	_, user, pass, port, err := nic.Resources().Security().Credential(creds, login, nic.Resources())
	if err != nil {
		panic(creds + " " + login + " " + err.Error())
	}
	out, err := exec.Command("nohup", "/start-postgres.sh", dbname, user, pass, port).Output()
	if err != nil {
		panic(err)
	}
	fmt.Println(string(out))
	time.Sleep(time.Second * 5)
}
