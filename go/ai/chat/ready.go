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

package chat

import "os"

// ReadyFile is written by MarkReady once ActivateChat has returned: the
// instance holds its reclaimed conversations and the router can see it. A
// readiness probe on this file makes the pod Ready only then, so whatever
// waits for every chat pod to be Ready waits for every instance to be up.
const ReadyFile = "/tmp/l8ai-chat-ready"

// MarkReady writes ReadyFile. Call it after ActivateChat returns.
func MarkReady() error {
	return os.WriteFile(ReadyFile, []byte("ready\n"), 0644)
}
