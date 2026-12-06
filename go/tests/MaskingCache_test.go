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
	"strings"
	"testing"

	"github.com/saichler/l8ai/go/ai/agent/masking"
)

// A message is masked once: a later turn (a new masker on the same cache)
// gets the same masked text from the cache and can still unmask the tokens in
// the answer, a changed text is masked again, and a clean text stays as is.
func TestMaskingCacheMasksOnce(t *testing.T) {
	cache := masking.NewTextCache(0)
	sensitive := "mail bob@example.com or call (555) 123-4567, SSN 123-45-6789, pay $1,200.50"
	clean := "how many devices are down?"

	first := newTestMasker()
	first.UseCache(cache)
	want := newTestMasker().MaskText(sensitive)
	if got := first.MaskMessage("m1", sensitive); got != want {
		t.Fatalf("cached masking differs from MaskText:\n got %s\nwant %s", got, want)
	}
	if strings.Contains(want, "bob@example.com") || strings.Contains(want, "123-45-6789") {
		t.Fatalf("not masked: %s", want)
	}
	if got := first.MaskMessage("m2", clean); got != clean {
		t.Fatalf("clean text changed: %s", got)
	}
	if cache.Len() != 2 {
		t.Fatalf("cache holds %d messages, want 2", cache.Len())
	}

	// The next turn: a hit gives the same text and restores the tokens.
	next := newTestMasker()
	next.UseCache(cache)
	if got := next.MaskMessage("m1", sensitive); got != want {
		t.Fatalf("cache hit differs:\n got %s\nwant %s", got, want)
	}
	if got := next.Unmask(want); got != sensitive {
		t.Fatalf("unmask after a cache hit:\n got %s\nwant %s", got, sensitive)
	}
	if cache.Len() != 2 {
		t.Fatalf("a hit added an entry: %d", cache.Len())
	}

	// A changed text of the same message is masked again.
	changed := sensitive + " or alice@example.org"
	got := next.MaskMessage("m1", changed)
	if strings.Contains(got, "alice@example.org") || got != newTestMasker().MaskText(changed) {
		t.Fatalf("changed text not masked again: %s", got)
	}
}

// The cache keeps two generations: a full generation is retired, and a hit
// in it moves the entry back to the current one.
func TestMaskingCacheGenerations(t *testing.T) {
	cache := masking.NewTextCache(2)
	m := newTestMasker()
	m.UseCache(cache)
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		m.MaskMessage(id, "text of "+id)
	}
	if n := cache.Len(); n > 4 {
		t.Fatalf("cache grew past two generations: %d", n)
	}
}
