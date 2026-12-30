package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/engine/driver/message"
	"github.com/AllenXu93/oneAgent/engine/driver/pi"
)

func init() { Register(piDriver{}) }

// piDriver runs `pi --mode rpc`. Pi's RPC has a real steer command, and one process
// serves one turn, as with Codex. The turn ends at agent_settled, not agent_end:
// retries, compaction and queued messages can still follow agent_end. Event handling
// follows Senate daemon/engine/pi_rpc.go and pi_events.go.
type piDriver struct{}

func (piDriver) MessageCodec() message.Codec { return pi.Messages() }

func (piDriver) ID() string          { return "pi" }
func (piDriver) DisplayName() string { return "Pi" }
func (piDriver) Command() string     { return "pi" }

func (piDriver) Capabilities() Capabilities {
	return Capabilities{
		Steer:        SteerNative,
		Fork:         true,
		SystemPrompt: true,
		NoTools:      true,
		Images:       true,
		// Pi clamps a level the chosen model cannot do.
		Efforts:     []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"},
		ModelSwitch: true,
		Compact:     true,
		Deltas:      true,
		Priority:    4,
	}
}

// Models reads `pi --list-models`, a table that some versions print to stderr. A model
// is named provider/model, which is what --model takes. The table says only whether a
// model thinks, and pi clamps a level the model cannot do, so a thinking model lists
// every level.
func (piDriver) Models(ctx context.Context, bin string, env []string) Catalog {
	data, err := runCatalog(ctx, bin, env, "--list-models")
	if err != nil {
		return unavailable
	}
	catalog := Catalog{Source: "cli"}
	header := false
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if !header {
			header = len(fields) >= 6 && fields[0] == "provider" && fields[1] == "model"
			continue
		}
		if len(fields) < 6 {
			continue
		}
		model := Model{ID: fields[0] + "/" + fields[1], Images: fields[5] == "yes", Efforts: []string{"off"}, Reasoning: ReasoningUnsupported}
		if fields[4] == "yes" {
			model.Efforts = slices.Clone(Efforts)
			model.Reasoning = ReasoningSupported
		}
		catalog.Models = append(catalog.Models, model)
	}
	if len(catalog.Models) == 0 {
		return unavailable
	}
	catalog.Default = piDefaultModel(env)
	return catalog
}

// piDefaultModel is the startup model in pi's settings.json, if it names one.
func piDefaultModel(env []string) string {
	dir := envValue(env, "PI_CODING_AGENT_DIR")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".pi", "agent")
	}
	var settings struct {
		Provider string `json:"defaultProvider"`
		Model    string `json:"defaultModel"`
	}
	if data, err := os.ReadFile(filepath.Join(dir, "settings.json")); err == nil {
		_ = json.Unmarshal(data, &settings)
	}
	if settings.Model == "" {
		return ""
	}
	return piModelName(settings.Provider, settings.Model)
}

func (piDriver) Sessions() SessionFiles { return piSessions{} }

// AttachArgs opens the session in Pi's interactive program.
func (piDriver) AttachArgs(_ context.Context, _, id string) ([]string, error) {
	return []string{"--session", id}, nil
}

func piModelName(provider, model string) string {
	if provider == "" {
		return model
	}
	return provider + "/" + model
}

// SkillDirs implements SkillLister.
func (piDriver) SkillDirs(home string) []string {
	return []string{filepath.Join(home, ".pi", "skills"), filepath.Join(home, ".pi", "agent", "skills")}
}

// ProjectSkillDirs implements ProjectSkillLister.
func (piDriver) ProjectSkillDirs(cwd string) []string {
	return []string{filepath.Join(cwd, ".pi", "skills")}
}
