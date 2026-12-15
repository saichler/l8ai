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

package executor

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	aicommon "github.com/saichler/l8ai/go/ai/common"
	"github.com/saichler/l8ai/go/types/l8ai"
	"github.com/saichler/l8types/go/ifs"
	"github.com/saichler/l8types/go/types/l8api"
)

// Files Tanto makes are stored through the FileStore service as the user,
// like a file the user attaches, and attached to Tanto's answer.
const (
	fileStoreService    = "FileStore"
	fileStoreArea       = byte(0)
	csvExportService    = "CsvExport"
	csvExportArea       = byte(0)
	maxFileBytes        = 5 * 1024 * 1024 // the file store's limit
	maxExportRows       = 10000
	exportTimeoutFactor = 4 // an export's request may take this many tool timeouts (30s -> 120s)
)

var (
	limitClauseRe = regexp.MustCompile(`(?i)\s+limit\s+(\d+)`)
	selectListRe  = regexp.MustCompile(`(?i)^\s*select\s+.+?\s+from\s+`)
	fileNameRe    = regexp.MustCompile(`[^A-Za-z0-9._ -]+`)
)

// RegisterFileTypes registers the FileStore and CsvExport messages the agent
// sends and decodes.
func RegisterFileTypes(registry ifs.IRegistry) {
	registry.Register(&l8api.L8FileUploadRequest{})
	registry.Register(&l8api.L8FileUploadResponse{})
	registry.Register(&l8api.L8FileDownloadRequest{})
	registry.Register(&l8api.L8FileDownloadResponse{})
	registry.Register(&l8api.L8CsvExportRequest{})
	registry.Register(&l8api.L8CsvExportResponse{})
}

// exportCSV exports the query's records through the CsvExport service, as the
// user, and attaches the CSV. The rows never go through the model: it gets
// the file's name, row count and columns.
func (this *Executor) exportCSV(args map[string]interface{}, call *Call) (string, string, error) {
	query, _ := args["query"].(string)
	m := fromRe.FindStringSubmatch(query)
	if m == nil {
		return "", "", errors.New("export_csv needs a query with a 'from <Model>' clause")
	}
	if aggRe.MatchString(query) {
		return "", "", errors.New("export_csv exports records; use 'select * from <Model> ...' (no aggregates)")
	}
	entry, err := this.resolve(m[1], call)
	if err != nil {
		return "", "", err
	}
	// The tool's columns become the query's select list.
	if columns := stringList(args["columns"]); len(columns) > 0 {
		query = selectListRe.ReplaceAllString(query, "select "+strings.Join(columns, ",")+" from ")
	}
	// At most maxExportRows, unless the query asks for fewer.
	if lm := limitClauseRe.FindStringSubmatch(query); lm == nil {
		query = strings.TrimSpace(query) + " limit " + strconv.Itoa(maxExportRows)
	} else if n, err := strconv.Atoi(lm[1]); err != nil || n <= 0 || n > maxExportRows {
		query = limitClauseRe.ReplaceAllString(query, " limit "+strconv.Itoa(maxExportRows))
	}

	req := &l8api.L8CsvExportRequest{ModelType: entry.Model, ServiceName: entry.Service,
		ServiceArea: int32(entry.Area), Query: &l8api.L8Query{Text: query, AaaId: call.AaaId}}
	// One export reads every page of the records, so it gets more time than one read.
	resp := this.vnic.ProximityRequest(csvExportService, csvExportArea, ifs.POST, req,
		this.timeout*exportTimeoutFactor, call.AaaId)
	if resp == nil {
		return "", "", errors.New("no response from the CSV export service")
	}
	if resp.Error() != nil {
		return "", "", resp.Error()
	}
	out, ok := resp.Element().(*l8api.L8CsvExportResponse)
	if !ok || out == nil {
		return "", "", errors.New("unexpected CSV export response")
	}

	header, _ := csv.NewReader(strings.NewReader(out.CsvData)).Read()
	name := fileName(stringArg(args, "file_name"), entry.Model, ".csv")
	file, err := this.store(name, "text/csv", []byte(out.CsvData), call)
	if err != nil {
		return "", "", err
	}
	result, _ := json.Marshal(map[string]interface{}{"file": file.FileName, "rows": out.RowCount, "columns": header,
		"truncated_at_max_rows": out.RowCount == maxExportRows, "attached": true})
	return string(result), "", nil
}

// createFile attaches text Tanto wrote (a report, a summary) as a file.
func (this *Executor) createFile(args map[string]interface{}, call *Call) (string, string, error) {
	content := stringArg(args, "content")
	if content == "" {
		return "", "", errors.New("create_file needs 'content'")
	}
	name := fileName(stringArg(args, "file_name"), "file", ".txt")
	file, err := this.store(name, mimeOf(name), []byte(content), call)
	if err != nil {
		return "", "", err
	}
	out, _ := json.Marshal(map[string]interface{}{"file": file.FileName, "bytes": file.FileSize, "attached": true})
	return string(out), "", nil
}

// store saves a file through the FileStore service as the user and adds it to
// the turn's attachments.
func (this *Executor) store(name, mimeType string, data []byte, call *Call) (*l8ai.ChatAttachment, error) {
	if len(data) > maxFileBytes {
		return nil, fmt.Errorf("the file is %d bytes, over the %d bytes limit; select fewer records or columns",
			len(data), maxFileBytes)
	}
	req := &l8api.L8FileUploadRequest{FileName: name, MimeType: mimeType, FileData: data,
		DocumentId: call.ConversationId, Version: 1}
	resp := this.vnic.ProximityRequest(fileStoreService, fileStoreArea, ifs.POST, req, this.timeout, call.AaaId)
	if resp == nil {
		return nil, errors.New("no response from the file store")
	}
	if resp.Error() != nil {
		return nil, resp.Error()
	}
	up, ok := resp.Element().(*l8api.L8FileUploadResponse)
	if !ok || up == nil || up.StoragePath == "" {
		return nil, errors.New("unexpected file store response")
	}
	call.files++
	a := &l8ai.ChatAttachment{
		AttachmentId: aicommon.DeterministicID("file|" + call.TurnId + "|" + strconv.Itoa(call.files)),
		StoragePath:  up.StoragePath, FileName: name, FileSize: int64(len(data)), MimeType: mimeType,
		Checksum: up.Checksum}
	call.Files = append(call.Files, a)
	return a, nil
}

// fileName makes a safe file name with an extension.
func fileName(requested, fallback, ext string) string {
	name := strings.TrimSpace(filepath.Base(strings.ReplaceAll(requested, "\\", "/")))
	name = strings.Trim(fileNameRe.ReplaceAllString(name, "_"), "._ ")
	if name == "" {
		name = fallback
	}
	if utf8.RuneCountInString(name) > 100 {
		name = string([]rune(name)[:100])
	}
	if filepath.Ext(name) == "" {
		name += ext
	}
	return name
}

func mimeOf(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".csv":
		return "text/csv"
	case ".md":
		return "text/markdown"
	case ".json":
		return "application/json"
	case ".html", ".htm":
		return "text/html"
	case ".xml":
		return "application/xml"
	case ".yaml", ".yml":
		return "application/yaml"
	}
	return "text/plain"
}

func stringArg(args map[string]interface{}, key string) string {
	s, _ := args[key].(string)
	return s
}

func stringList(v interface{}) []string {
	list, _ := v.([]interface{})
	result := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			result = append(result, strings.TrimSpace(s))
		}
	}
	return result
}
