package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type Adapter interface {
	Name() string
	DriverKind() string
	Model() string
	Run(ctx context.Context, job Job, env SandboxEnv, sink EventSink) (RunResult, error)
}

type SandboxEnv struct {
	WorkDir       string
	MCPConfigPath string
	MCPURL        string
	Token         string
}

type mcpConfigFile struct {
	MCPServers map[string]mcpServerEntry `json:"mcpServers"`
}

type mcpServerEntry struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

func NewSandboxEnv(serverURL, mcpURL, token string) (SandboxEnv, error) {
	workDir, err := os.MkdirTemp("", "arachne-job-*")
	if err != nil {
		return SandboxEnv{}, fmt.Errorf("create sandbox dir: %w", err)
	}

	effectiveMCP := strings.TrimSpace(mcpURL)
	if effectiveMCP == "" && strings.TrimSpace(serverURL) != "" {
		effectiveMCP = strings.TrimRight(strings.TrimSpace(serverURL), "/") + "/mcp?profile=harness"
	}

	env := SandboxEnv{
		WorkDir: workDir,
		MCPURL:  effectiveMCP,
		Token:   token,
	}

	if effectiveMCP != "" {
		entry := mcpServerEntry{
			Type: "http",
			URL:  effectiveMCP,
		}
		if token != "" {
			entry.Headers = map[string]string{
				"Authorization": "Bearer " + token,
			}
		}
		raw, err := json.MarshalIndent(mcpConfigFile{
			MCPServers: map[string]mcpServerEntry{
				"arachne": entry,
			},
		}, "", "  ")
		if err != nil {
			_ = os.RemoveAll(workDir)
			return SandboxEnv{}, fmt.Errorf("marshal mcp config: %w", err)
		}

		cfgPath := filepath.Join(workDir, "mcp.json")
		if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
			_ = os.RemoveAll(workDir)
			return SandboxEnv{}, fmt.Errorf("write mcp config: %w", err)
		}
		env.MCPConfigPath = cfgPath
	}

	return env, nil
}

func (e SandboxEnv) Cleanup() error {
	var firstErr error
	if e.MCPConfigPath != "" {
		if err := os.Remove(e.MCPConfigPath); err != nil && !os.IsNotExist(err) {
			firstErr = err
		}
	}
	if e.WorkDir != "" {
		if err := os.RemoveAll(e.WorkDir); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func FormatPrompt(p JobPayload) string {
	system := strings.TrimSpace(p.System)
	question := strings.TrimSpace(p.Question)

	var msgs []Message
	for _, m := range p.Messages {
		if strings.TrimSpace(m.Content) != "" {
			msgs = append(msgs, m)
		}
	}

	if system == "" && len(msgs) == 1 && strings.EqualFold(strings.TrimSpace(msgs[0].Role), "user") {
		return strings.TrimSpace(msgs[0].Content)
	}
	if system == "" && len(msgs) == 0 {
		return question
	}

	var sections []string
	if system != "" {
		sections = append(sections, "System:\n"+system)
	}
	for _, m := range msgs {
		role := formatRoleLabel(m.Role)
		sections = append(sections, role+":\n"+strings.TrimSpace(m.Content))
	}
	if len(msgs) == 0 && question != "" {
		sections = append(sections, "User:\n"+question)
	}
	return strings.Join(sections, "\n\n")
}

func formatRoleLabel(role string) string {
	r := strings.ToLower(strings.TrimSpace(role))
	if r == "" {
		return "User"
	}
	return strings.ToUpper(r[:1]) + r[1:]
}

// limitedBuffer caps captured stderr so a verbose subprocess cannot exhaust memory.
type limitedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func newLimitedBuffer(max int) *limitedBuffer {
	return &limitedBuffer{max: max}
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			b.buf.Write(p[:rem])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(b.buf.String())
}
