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

	"github.com/saichler/l8types/go/ifs"
)

// OrmGet sends a read to a chat-orm service in area 81 and returns the
// non-nil elements of the response. With no destination, the vnet sends it to
// one chat-orm replica; each has its own copy, with no transaction or leader.
func OrmGet(vnic ifs.IVNic, serviceName string, query interface{}, timeoutSeconds int) ([]interface{}, error) {
	resp := vnic.Request("", serviceName, ServiceArea, ifs.GET, query, timeoutSeconds)
	return ElementsOf(resp, serviceName)
}

// ElementsOf returns the non-nil elements of a response from a service, or an
// error if there is no response or the response is an error.
func ElementsOf(resp ifs.IElements, serviceName string) ([]interface{}, error) {
	if resp == nil {
		return nil, errors.New("no response from " + serviceName)
	}
	if resp.Error() != nil {
		return nil, resp.Error()
	}
	result := make([]interface{}, 0)
	for _, e := range resp.Elements() {
		if e != nil {
			result = append(result, e)
		}
	}
	return result, nil
}

// IsLeader reports whether this node leads the service (or its service group).
func IsLeader(vnic ifs.IVNic, serviceName string) bool {
	return vnic.Resources().Services().GetLeader(serviceName, ServiceArea) == vnic.Resources().SysConfig().LocalUuid
}
