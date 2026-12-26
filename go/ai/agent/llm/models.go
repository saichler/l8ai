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

package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	modelListTimeout = 20 * time.Second
	modelListMaxSize = 4 << 20
)

// ListModels returns the model ids the provider of p serves now (GET
// {base}/models). An empty list is an error: it never describes a usable
// provider.
func ListModels(ctx context.Context, p *Profile, e *Endpoints) ([]string, error) {
	base := strings.TrimSuffix(strings.TrimRight(p.BaseURL, "/"), "/messages")
	url := e.Resolve(ctx, base+"/models")
	if p.Kind == KindAnthropic {
		url += "?limit=1000"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if p.Kind == KindAnthropic {
		req.Header.Set("x-api-key", p.APIKey)
		req.Header.Set("anthropic-version", anthropicVersion)
	} else if p.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.APIKey)
	}
	resp, err := e.HTTPClient(modelListTimeout).Do(req)
	if err != nil {
		e.Failed(url)
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(url + " answered " + resp.Status)
	}
	list := struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}{}
	if err = json.NewDecoder(io.LimitReader(resp.Body, modelListMaxSize)).Decode(&list); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(list.Data))
	for _, model := range list.Data {
		if model.ID != "" {
			ids = append(ids, model.ID)
		}
	}
	if len(ids) == 0 {
		return nil, errors.New(url + " lists no models")
	}
	return ids, nil
}
