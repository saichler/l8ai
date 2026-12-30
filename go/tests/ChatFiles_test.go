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

package tests

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	aicommon "github.com/saichler/l8ai/go/ai/common"
	"github.com/saichler/l8ai/go/types/l8ai"
	"github.com/saichler/l8services/go/services/filestore"
	"github.com/saichler/l8types/go/ifs"
	"google.golang.org/protobuf/proto"
)

// postFile sends a message with one file and returns the message's ID.
func postFile(aaaId, conv string, file *l8ai.ChatAttachment) (string, ifs.IElements) {
	id := uuid.NewString()
	resp := env.call(aicommon.ChatMsgService, ifs.POST, &l8ai.ChatMessage{MessageId: id, ConversationId: conv,
		Body: "see the file", Attachments: []*l8ai.ChatAttachment{file}}, aaaId)
	return id, resp
}

// expectFile reads a message by its ID and compares its file.
func expectFile(t *testing.T, aaaId, conv, id, name string, data []byte) *l8ai.ChatAttachment {
	t.Helper()
	m, err := env.readMessage(aaaId, conv, id)
	if err != nil {
		t.Fatalf("read the message with its file: %v", err)
	}
	if len(m.Attachments) != 1 {
		t.Fatalf("the message has %d files", len(m.Attachments))
	}
	a := m.Attachments[0]
	if a.FileName != name || !bytes.Equal(a.Content, data) || a.FileSize != int64(len(data)) || a.Checksum == "" {
		t.Fatalf("file %q, %d bytes (size %d, checksum %q); expected %q, %d bytes", a.FileName, len(a.Content),
			a.FileSize, a.Checksum, name, len(data))
	}
	return a
}

// expectNoContent checks that messages name their file but don't carry it.
func expectNoContent(t *testing.T, what string, list []*l8ai.ChatMessage, id string) {
	t.Helper()
	for _, m := range list {
		if m.MessageId != id {
			continue
		}
		if len(m.Attachments) != 1 || m.Attachments[0].StoragePath == "" {
			t.Fatalf("%s: the file is not named: %+v", what, m.Attachments)
		}
		if len(m.Attachments[0].Content) != 0 {
			t.Fatalf("%s carries the file's content", what)
		}
		return
	}
	t.Fatalf("%s: the message is missing, got seqs %v", what, seqsOf(list))
}

// T6: a member gets the file with a read of its message, from the window and
// from chat-orm; pages, pushes and the gap fill never carry the content.
func TestChatFileOnlyInItsMessage(t *testing.T) {
	op, op2, conv := newDM(t)
	data := []byte("CONTENT-MARKER-" + uuid.NewString())
	if resp := env.register(msgQuery(conv, "", "limit 10 page 0"), op2, "files"); failed(resp) {
		t.Fatalf("register: %v", errOf(resp))
	}
	id, resp := postFile(op, conv, attachment("notes.txt", "text/plain", data))
	if failed(resp) {
		t.Fatalf("send: %v", errOf(resp))
	}
	expectFile(t, op2, conv, id, "notes.txt", data)
	expectNoContent(t, "the page", messages(env.read(aicommon.ChatMsgService, msgQuery(conv, "", "limit 10 page 0"), op2)), id)

	resp = env.read(aicommon.ChatSyncService, "select * from ChatSync where conversationId="+conv+
		" and notifSeq>0 and lastMsgSeq=0", op2)
	if failed(resp) {
		t.Fatalf("gap fill: %v", errOf(resp))
	}
	sync, _ := resp.Element().(*l8ai.ChatSync)
	if raw, err := proto.Marshal(sync); err != nil || !bytes.Contains(raw, []byte(id)) || bytes.Contains(raw, data) {
		t.Fatalf("the gap fill misses the message or carries the content (%v): %+v", err, sync)
	}

	sets := pushesFor(id)
	for i := 0; i < 50 && len(sets) == 0; i++ {
		time.Sleep(100 * time.Millisecond)
		sets = pushesFor(id)
	}
	if len(sets) == 0 {
		t.Fatal("the message was not pushed")
	}
	for _, set := range sets {
		raw, err := proto.Marshal(set)
		if err != nil || !bytes.Contains(raw, []byte("notes.txt")) || bytes.Contains(raw, data) {
			t.Fatalf("a push misses the file's name or carries its content (%v)", err)
		}
	}

	// Past the window, the message comes from chat-orm.
	sendN(t, op, conv, "later", testRingSize+1)
	time.Sleep(2 * time.Second) // the write-behind flushes every second
	expectNoContent(t, "the page from chat-orm",
		messages(env.read(aicommon.ChatMsgService, msgQuery(conv, " and seq<2", "limit 10 page 0"), op2)), id)
	expectFile(t, op2, conv, id, "notes.txt", data)
}

// T7: a user who is not a member can't read the file.
func TestChatFileMembersOnly(t *testing.T) {
	op, _, conv := newDM(t)
	id, resp := postFile(op, conv, attachment("private.txt", "text/plain", []byte("private")))
	if failed(resp) {
		t.Fatalf("send: %v", errOf(resp))
	}
	expectFile(t, op, conv, id, "private.txt", []byte("private"))
	if _, err := env.readMessage(sessionViewer, conv, id); err == nil || !strings.Contains(err.Error(), "not a member") {
		t.Fatalf("a non-member's read of the file: %v", err)
	}
}

// T8: the sender is told when a file is over 5 MB or has no content; a file of
// exactly 5 MB is accepted.
func TestChatFileLimits(t *testing.T) {
	op, op2, conv := newDM(t)
	max := bytes.Repeat([]byte("x"), filestore.MaxFileSize)
	if _, resp := postFile(op, conv, attachment("big.bin", "", append(max, 'x'))); !failed(resp) ||
		!strings.Contains(errOf(resp), "over the 5242880 bytes limit") {
		t.Fatalf("a file over 5 MB: %v", errOf(resp))
	}
	if _, resp := postFile(op, conv, attachment("empty.txt", "", nil)); !failed(resp) ||
		!strings.Contains(errOf(resp), "no content") {
		t.Fatalf("a file without content: %v", errOf(resp))
	}
	id, resp := postFile(op, conv, attachment("max.bin", "", max))
	if failed(resp) {
		t.Fatalf("a 5 MB file: %v", errOf(resp))
	}
	expectFile(t, op2, conv, id, "max.bin", max)
}

// T8: a name with ../ stays inside the conversation's folder, and a storage
// path named by the sender is not used.
func TestChatFilePathIsTheServers(t *testing.T) {
	op, op2, conv := newDM(t)
	a := attachment("../../../escape.txt", "text/plain", []byte("inside"))
	a.StoragePath = "/etc/hostname"
	id, resp := postFile(op, conv, a)
	if failed(resp) {
		t.Fatalf("send: %v", errOf(resp))
	}
	stored := expectFile(t, op2, conv, id, "escape.txt", []byte("inside"))
	if want := filepath.Join(filestore.StorageRoot, conv, "1", "escape.txt"); stored.StoragePath != want {
		t.Fatalf("stored at %s, expected %s", stored.StoragePath, want)
	}
}

// T9: a message sent twice is stored once, with its file.
func TestChatFileResendIsNoOp(t *testing.T) {
	op, op2, conv := newDM(t)
	data := []byte("once")
	id, resp := postFile(op, conv, attachment("once.txt", "text/plain", data))
	if failed(resp) {
		t.Fatalf("send: %v", errOf(resp))
	}
	path := expectFile(t, op2, conv, id, "once.txt", data).StoragePath
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the stored file: %v", err)
	}
	if bytes.Contains(before, data) {
		t.Fatal("the file is not encrypted on the disk")
	}
	resend := &l8ai.ChatMessage{MessageId: id, ConversationId: conv, Body: "see the file",
		Attachments: []*l8ai.ChatAttachment{attachment("once.txt", "text/plain", []byte("twice"))}}
	if resp = env.call(aicommon.ChatMsgService, ifs.POST, resend, op); failed(resp) {
		t.Fatalf("resend: %v", errOf(resp))
	}
	expectSeqs(t, "after a resend", messages(env.read(aicommon.ChatMsgService, msgQuery(conv, "", "limit 10 page 0"), op2)), 1, 1)
	expectFile(t, op2, conv, id, "once.txt", data)
}
