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
	"github.com/saichler/l8ai/go/types/l8aitest"
	"github.com/saichler/l8reflect/go/reflect/introspecting"
	"github.com/saichler/l8types/go/ifs"
	"github.com/saichler/l8utils/go/utils/logger"
	"github.com/saichler/l8utils/go/utils/registry"
	"github.com/saichler/l8utils/go/utils/resources"
	"google.golang.org/protobuf/encoding/protojson"
)

// maskingResources holds the test models in a registry and introspector of
// their own: the masker reads the aimask decorators from the model's node.
func maskingResources() ifs.IResources {
	res := resources.NewResources(logger.NewLoggerDirectImpl(&logger.FmtLogMethod{}))
	res.Set(registry.NewRegistry())
	res.Set(introspecting.NewIntrospect(res.Registry()))
	res.Registry().Register(&l8aitest.TestEmployee{})
	res.Registry().Register(&l8aitest.TestEmployeeList{})
	return res
}

func newTestMasker() *masking.Masker {
	return masking.NewMasker(masking.NodeResolver(maskingResources()), []byte("secret"), "conv-1")
}

func employeesJSON(t *testing.T) string {
	t.Helper()
	list := &l8aitest.TestEmployeeList{}
	for _, e := range testEmployees() {
		list.List = append(list.List, e.(*l8aitest.TestEmployee))
	}
	data, err := protojson.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The aimask fields are masked through the node: a scalar, a list item by
// item, a whole nested message, and a field of the messages of a map.
func TestMaskingThroughTheNode(t *testing.T) {
	m := newTestMasker()
	out, err := m.MaskJSON(employeesJSON(t), "TestEmployee")
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"NID-111-22", "120000", "jo@corp.example", "+1-555-0100", `"age":"41"`, `"age":41`} {
		if strings.Contains(out, secret) {
			t.Fatalf("a masked value is in the result: %s in %s", secret, out)
		}
	}
	for _, clear := range []string{"core-1", "078-05-1120", `"amount":"5000"`, `"kind":"phone"`, `"tags":["a","b"]`} {
		if !strings.Contains(out, clear) {
			t.Fatalf("an unannotated value was changed: %s missing in %s", clear, out)
		}
	}
	if !strings.Contains(out, `"emails":["[MASK_`) {
		t.Fatalf("expected the list to be masked item by item: %s", out)
	}
	if !strings.Contains(out, `"salary":"[MASK_`) {
		t.Fatalf("expected the whole nested message to be one token: %s", out)
	}
	if !strings.Contains(m.Unmask(out), "NID-111-22") {
		t.Fatal("the values are not restored for the user")
	}
}

// Aggregates of a masked field are masked, by their expression and by the
// name the query language gives them; the others stay.
func TestMaskingAggregates(t *testing.T) {
	m := newTestMasker()
	out, err := m.MaskJSON(`{"sumAge":105,"sum(salary.amount)":280000,"sumBonus.amount":5000,"count":3}`, "TestEmployee")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "105") || strings.Contains(out, "280000") {
		t.Fatalf("an aggregate of a masked field is in clear: %s", out)
	}
	if !strings.Contains(out, `"sumBonus.amount":5000`) || !strings.Contains(out, `"count":3`) {
		t.Fatalf("an aggregate of an unmasked field was masked: %s", out)
	}
}

// A result that can't be masked is an error, never the data; a result about
// no model is returned as is.
func TestMaskingFailsInsteadOfFallingBack(t *testing.T) {
	m := newTestMasker()
	out, err := m.MaskJSON(`{"nationalId":"NID-111-22"}`, "NotRegistered")
	if err == nil || out != "" || !strings.Contains(err.Error(), "NotRegistered is not registered") {
		t.Fatalf("expected an error for a model that is not registered, got %q, %v", out, err)
	}
	out, err = m.MaskJSON("national id NID-111-22", "TestEmployee")
	if err == nil || out != "" || !strings.Contains(err.Error(), "not JSON") {
		t.Fatalf("expected an error for a result that is not JSON, got %q, %v", out, err)
	}
	out, err = m.MaskJSON("Sales: Orders, Customers", "")
	if err != nil || out != "Sales: Orders, Customers" {
		t.Fatalf("expected a result about no model as is, got %q, %v", out, err)
	}
}
