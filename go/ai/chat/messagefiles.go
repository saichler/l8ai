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

import (
	"errors"
	"path/filepath"
	"strconv"

	"github.com/saichler/l8ai/go/types/l8ai"
	"github.com/saichler/l8services/go/services/filestore"
	"github.com/saichler/l8srlz/go/serialize/object"
	"github.com/saichler/l8types/go/types/l8api"
)

// fileStore is the FileStore code of l8services (5 MB limit, checksum,
// encryption, path), called inside this process: the files of a conversation
// are on the disk of the instance that owns it. The FileStore service is not
// activated here, so the uploads of forms never reach a chat instance.
var fileStore = &filestore.FileStore{}

// fileVersion is the version directory of every chat file. A new file with the
// same name in the same conversation replaces the earlier one.
const fileVersion = 1

// storeFiles stores the files a new message carries and strips their content,
// so it never reaches the window, a push or chat-orm. The storage path is
// always the one the file was stored at, never one the sender named. The
// caller holds the conversation's lock.
func (this *messageStore) storeFiles(m *l8ai.ChatMessage) error {
	for _, a := range m.Attachments {
		if a == nil {
			continue
		}
		// The name comes from the sender: only its last part is used in the path.
		name := filepath.Base(a.FileName)
		resp := fileStore.Post(object.New(nil, &l8api.L8FileUploadRequest{FileName: name, MimeType: a.MimeType,
			FileData: a.Content, DocumentId: m.ConversationId, Version: fileVersion}), this.inst.vnic)
		if resp.Error() != nil {
			return errors.New("chat: storing file " + strconv.Quote(a.FileName) + ": " + resp.Error().Error())
		}
		stored, ok := resp.Element().(*l8api.L8FileUploadResponse)
		if !ok || stored == nil {
			return errors.New("chat: storing file " + strconv.Quote(a.FileName) + ": unexpected response")
		}
		a.StoragePath, a.FileName, a.FileSize, a.Checksum = stored.StoragePath, name, stored.FileSize, stored.Checksum
		if a.MimeType == "" {
			a.MimeType = stored.MimeType
		}
		a.Content = nil
	}
	return nil
}

// messageWithFiles returns one message of the conversation with the content of
// its files, or nil when the conversation has no such message. The files are
// read under the conversation's lock, so none is replaced while it is read.
func (this *messageStore) messageWithFiles(c *conversation, conversationId, messageId string) (*l8ai.ChatMessage, error) {
	m, err := this.findMessage(conversationId, messageId)
	if err != nil || m == nil {
		return nil, err
	}
	m = cloneMessage(m)
	c.mtx.Lock()
	defer c.mtx.Unlock()
	for _, a := range m.Attachments {
		if a == nil {
			continue
		}
		resp := fileStore.Put(object.New(nil, &l8api.L8FileDownloadRequest{StoragePath: a.StoragePath}), this.inst.vnic)
		if resp.Error() != nil {
			return nil, errors.New("chat: reading file " + strconv.Quote(a.FileName) + ": " + resp.Error().Error())
		}
		file, ok := resp.Element().(*l8api.L8FileDownloadResponse)
		if !ok || file == nil {
			return nil, errors.New("chat: reading file " + strconv.Quote(a.FileName) + ": unexpected response")
		}
		a.Content = file.FileData
	}
	return m, nil
}

// findMessage returns a message from the conversation's window, or from
// chat-orm when it is older than the window.
func (this *messageStore) findMessage(conversationId, messageId string) (*l8ai.ChatMessage, error) {
	this.mtx.RLock()
	if w := this.conversations[conversationId]; w != nil {
		for i := len(w.messages) - 1; i >= 0; i-- {
			if m := w.messages[i]; m.MessageId == messageId {
				this.mtx.RUnlock()
				return m, nil
			}
		}
	}
	this.mtx.RUnlock()
	elems, err := this.inst.readMessages("select * from ChatMessage where conversationId=" + conversationId +
		" and messageId=" + messageId)
	if err != nil {
		return nil, errors.New("chat: reading message " + messageId + " from chat-orm: " + err.Error())
	}
	for _, e := range elems {
		if m, ok := e.(*l8ai.ChatMessage); ok && m != nil && m.ConversationId == conversationId && m.MessageId == messageId {
			return m, nil
		}
	}
	return nil, nil
}
