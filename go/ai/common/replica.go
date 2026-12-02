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

package common

import (
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/saichler/l8bus/go/overlay/health"
	"github.com/saichler/l8types/go/ifs"
)

// Chat messages are saved per replica: chat-orm replica N provides ChatMsgDb in
// service area N, and chat replica N saves and loads its messages there. The
// replica number comes from the pod's hostname (health.ReplicaOf).

// HostReplica returns this pod's replica number, the number at the end of its
// hostname. Programs call it before they create their resources, to name their
// alias.
func HostReplica() (byte, error) {
	hostname, err := os.Hostname()
	if err != nil {
		return 0, err
	}
	replica, err := health.ReplicaOf(hostname)
	if err != nil {
		return 0, err
	}
	return parseReplica(replica)
}

// MessageArea returns the ChatMsgDb service area of this node: its replica
// number, set in its system config by health.SetReplicaFromHostname.
func MessageArea(r ifs.IResources) (byte, error) {
	replica := r.SysConfig().Replica
	if replica == "" {
		return 0, errors.New("this node has no replica number; chat messages are saved per replica")
	}
	return parseReplica(replica)
}

// ReplicaAlias returns the alias of a replica, such as "chat-orm-01".
func ReplicaAlias(prefix string, replica byte) string {
	return prefix + "-" + twoDigits(replica)
}

// ReplicaDbName returns the database of a chat-orm replica, such as
// "problerchat_01". The name has no hyphen, because the database is created
// with an unquoted name.
func ReplicaDbName(name string, replica byte) string {
	return name + "_" + twoDigits(replica)
}

func twoDigits(replica byte) string {
	return fmt.Sprintf("%02d", replica)
}

func parseReplica(replica string) (byte, error) {
	n, err := strconv.ParseUint(replica, 10, 8)
	if err != nil {
		return 0, errors.New("invalid replica number '" + replica + "'")
	}
	return byte(n), nil
}
