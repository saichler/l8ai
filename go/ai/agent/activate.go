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

// Package agent activates the Tanto agent (plan §7): the ChatAgent service,
// its LLM clients, the cluster-wide model catalog, masking and the tools.
package agent

import (
	"context"
	"crypto/rand"
	"time"

	"github.com/saichler/l8ai/go/ai/agent/catalog"
	"github.com/saichler/l8ai/go/ai/agent/llm"
	"github.com/saichler/l8ai/go/ai/agent/modelsync"
	"github.com/saichler/l8ai/go/ai/agent/tools"
	"github.com/saichler/l8ai/go/ai/agent/turn"
	aicommon "github.com/saichler/l8ai/go/ai/common"
	"github.com/saichler/l8ai/go/types/l8ai"
	"github.com/saichler/l8types/go/ifs"
)

// The ChatAgent service receives the incoming message (F6).
var _ ifs.IServiceMessageHandler = (*turn.Service)(nil)

// Defaults of AgentConfig.
const (
	DefaultMaxToolCalls       = 10
	DefaultMaxConcurrentTurns = 4096
	DefaultToolTimeoutSeconds = 30
	catalogRefreshEvery       = 30 * time.Second
)

// AgentConfig configures an agent instance.
type AgentConfig struct {
	// RegisterTypes registers the adopter's models, as its web server does,
	// so describe_model and create/update can read them.
	RegisterTypes func(ifs.IResources)
	// SystemPrompt is appended to turn.DefaultSystemPrompt (adopter domain hints).
	SystemPrompt string
	// HelpDocs is the markdown answered by '@help' prompts.
	HelpDocs string
	// WebToolsURL is the web tools service of '@web' prompts; empty answers
	// them from model knowledge.
	WebToolsURL string
	// Fallbacks maps the main URL of a service (an LLM provider's base URL
	// or WebToolsURL) to a fallback URL of the same service, e.g. its LAN
	// address. The main URL is probed at start; when it does not answer
	// within llm.ProbeTimeout the fallback is used, and a request that cannot
	// reach the URL in use probes again. Only the origins (scheme, host,
	// port) count: request paths are kept.
	Fallbacks map[string]string
	// TrustedCAs is PEM CA certificates trusted besides the system ones, for
	// fallbacks serving a private CA's certificate.
	TrustedCAs string
	// ServiceMap overrides or adds model → service entries of the catalog (N6).
	ServiceMap map[string]catalog.ServiceRef
	// MaskingSecret keys the deterministic mask tokens. It must be the same on
	// every agent instance so tokens are stable across instances; when empty a
	// random secret is used and tokens are stable within this instance only.
	MaskingSecret string
	// LlmRequestsPerMinute is each provider's quota, shared by the live agent
	// instances (0: unlimited).
	LlmRequestsPerMinute int
	MaxToolCalls         int
	MaxConcurrentTurns   int
	ToolTimeoutSeconds   int
	// Chat holds the shared limits (turn timeout, context window, output and
	// tool result tokens, compaction); nil uses the defaults.
	Chat *aicommon.ChatConfig
}

// CallRegisterModels registers the adopter's models on res through the
// adopter's own registration function (e.g. the one its web server uses), so
// Tanto knows every model the UI serves without importing the adopter.
func CallRegisterModels(res ifs.IResources, register func(ifs.IResources)) {
	if register != nil {
		register(res)
	}
}

// ActivateAgent activates a ChatAgent instance on the vnic.
func ActivateAgent(cfg AgentConfig, vnic ifs.IVNic) *turn.Agent {
	res := vnic.Resources()
	aicommon.RegisterTypes(res)
	CallRegisterModels(res, cfg.RegisterTypes)
	settings := &turn.Settings{SystemPrompt: cfg.SystemPrompt, HelpDocs: cfg.HelpDocs,
		MaxToolCalls:       orDefault(cfg.MaxToolCalls, DefaultMaxToolCalls),
		MaxConcurrentTurns: orDefault(cfg.MaxConcurrentTurns, DefaultMaxConcurrentTurns),
		ToolTimeoutSeconds: orDefault(cfg.ToolTimeoutSeconds, DefaultToolTimeoutSeconds),
		Chat:               cfg.Chat}
	if settings.Chat == nil {
		settings.Chat = aicommon.NewChatConfig()
	}
	secret := []byte(cfg.MaskingSecret)
	if len(secret) == 0 {
		res.Logger().Warning("ChatAgent: no MaskingSecret; mask tokens are stable on this instance only")
		secret = make([]byte, 32)
		_, _ = rand.Read(secret)
	}
	c := catalog.New(res, cfg.ServiceMap)
	// Learn model → service from the services' web descriptors, as the web
	// server learns its routes (plan §7.3).
	catalog.ActivateDescriptorListener(c, vnic)
	endpoints, err := llm.NewEndpoints(cfg.Fallbacks, cfg.TrustedCAs,
		func(msg string) { res.Logger().Info("ChatAgent: ", msg) })
	if err != nil {
		res.Logger().Error("ChatAgent: fallbacks not used: ", err.Error())
		endpoints = nil
	}
	go endpoints.ProbeAll(context.Background())
	factory := llm.NewFactory(endpoints)
	a := turn.NewAgent(settings, vnic, c, factory, secret,
		tools.NewWeb(cfg.WebToolsURL, endpoints))

	// Activated as stateful (DR30); the chat instances find it in the health records.
	vnic.Resources().Registry().Register(&turn.Service{})
	sla := ifs.NewServiceLevelAgreement(&turn.Service{}, aicommon.ChatAgentService, aicommon.ServiceArea, true, nil)
	sla.SetServiceItem(&l8ai.ChatAgentTurn{})
	sla.SetPrimaryKeys("TurnId")
	sla.SetArgs(a)
	if _, err := vnic.Resources().Services().Activate(sla, vnic); err != nil {
		res.Logger().Error("ChatAgent: activate: ", err.Error())
	}

	go refresh(vnic, c, factory, cfg.LlmRequestsPerMinute)
	go syncModels(vnic, endpoints)
	return a
}

// refresh keeps the catalog current (services start on other nodes after
// this one) and splits the provider quota over the live agent instances.
func refresh(vnic ifs.IVNic, c *catalog.Catalog, factory *llm.Factory, quotaPerMinute int) {
	for {
		if quotaPerMinute > 0 {
			instances := len(aicommon.Participants(vnic.Resources(), aicommon.ChatAgentService))
			if instances < 1 {
				instances = 1
			}
			factory.SetRate(float64(quotaPerMinute) / float64(instances))
		}
		time.Sleep(catalogRefreshEvery)
		c.Refresh()
	}
}

// syncModels keeps the LLM providers and profiles on the models actually
// served. It waits first: the provider records arrive after activation.
func syncModels(vnic ifs.IVNic, endpoints *llm.Endpoints) {
	for {
		time.Sleep(catalogRefreshEvery)
		modelsync.Sync(context.Background(), vnic, endpoints)
	}
}

func orDefault(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}
