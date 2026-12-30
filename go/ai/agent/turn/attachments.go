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

package turn

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	aicommon "github.com/saichler/l8ai/go/ai/common"
	"github.com/saichler/l8ai/go/types/l8ai"
)

// Files attached to the users' messages are read with their message, as the
// user, and their text is put into the message the model sees. These caps keep
// a turn's context bounded.
const (
	maxAttachmentBytes = 64 * 1024  // one file
	maxAttachmentTotal = 256 * 1024 // all the files of a turn's messages
)

// filesFunc returns a message's attachments with the content of the files.
type filesFunc func(m *l8ai.ChatMessage, aaaId string) ([]*l8ai.ChatAttachment, error)

// messageFiles reads a message's files: a read of one message by its ID
// returns it with the content of its files.
func (this *Agent) messageFiles(m *l8ai.ChatMessage, aaaId string) ([]*l8ai.ChatAttachment, error) {
	files, err := this.readFiles(m, aaaId)
	if err != nil {
		this.vnic.Resources().Logger().Warning("ChatAgent: files of message ", m.MessageId, " not read: ", err.Error())
	}
	return files, err
}

func (this *Agent) readFiles(m *l8ai.ChatMessage, aaaId string) ([]*l8ai.ChatAttachment, error) {
	elems, err := this.routerGet(aicommon.ChatMsgService, "select * from ChatMessage where conversationId="+
		m.ConversationId+" and messageId="+m.MessageId, aaaId)
	if err != nil {
		return nil, err
	}
	for _, e := range elems {
		if read, ok := e.(*l8ai.ChatMessage); ok && read != nil && read.MessageId == m.MessageId {
			return read.Attachments, nil
		}
	}
	return nil, errors.New("message " + m.MessageId + " not found")
}

// inlineAttachments puts the text of the files attached to the users'
// messages of tail into those messages, after their text, between
// [Attached file "name"] and [End of attached file "name"]. A file that is
// not text, cannot be read or does not fit is named with the reason instead.
// The newest messages are read first, so their files fit the cap.
func inlineAttachments(tail []*l8ai.ChatMessage, aaaId string, read filesFunc) {
	budget := maxAttachmentTotal
	for i := len(tail) - 1; i >= 0; i-- {
		m := tail[i]
		if m == nil || m.SenderId == aicommon.TantoUserId || len(m.Attachments) == 0 {
			continue
		}
		parts := make([]string, 0, len(m.Attachments)+1)
		if strings.TrimSpace(m.Body) != "" {
			parts = append(parts, m.Body)
		}
		files := m.Attachments
		var err error
		if budget > 0 {
			if files, err = read(m, aaaId); err != nil {
				files = m.Attachments
			}
		}
		for _, a := range files {
			if a != nil {
				parts = append(parts, attachmentText(a, err, &budget))
			}
		}
		m.Body = strings.Join(parts, "\n\n")
	}
}

// attachmentText is the text of one file; err says why its message's files
// could not be read.
func attachmentText(a *l8ai.ChatAttachment, err error, budget *int) string {
	name, data := a.FileName, a.Content
	if *budget <= 0 {
		return fmt.Sprintf("[Attached file %q: not read, the attached files of this conversation are too large]", name)
	}
	if err != nil {
		return fmt.Sprintf("[Attached file %q could not be read: %s]", name, err.Error())
	}
	if !isText(data) {
		kind := a.MimeType
		if kind == "" {
			kind = "binary"
		}
		return fmt.Sprintf("[Attached file %q (%s, %d bytes) is not a text file; its content cannot be read]",
			name, kind, len(data))
	}
	limit := maxAttachmentBytes
	if *budget < limit {
		limit = *budget
	}
	text, note := string(data), ""
	if len(text) > limit {
		text = cutUTF8(text, limit)
		note = fmt.Sprintf(" (only the first %d of %d bytes)", len(text), len(data))
	}
	*budget -= len(text)
	return fmt.Sprintf("[Attached file %q%s]\n%s\n[End of attached file %q]", name, note, text, name)
}

// isText reports whether data is UTF-8 text (no NUL bytes).
func isText(data []byte) bool {
	return utf8.Valid(data) && !bytes.Contains(data, []byte{0})
}

// cutUTF8 shortens text to at most n bytes without splitting a character.
func cutUTF8(text string, n int) string {
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n]
}
