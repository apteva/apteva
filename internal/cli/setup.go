package cli

import (
	"errors"
	"os"

	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// setupConfig holds the choices made during onboarding.
type setupConfig struct {
	Remote          bool
	RemoteURL       string
	RemoteEmail     string
	RemotePass      string
	RemoteAPIKey    string
	Provider        string
	APIKey          string
	AccountEmail    string
	AccountPassword string
	Tools           bool
	Computer        bool
	ComputerType    string // "local" or "browserbase"
	BrowserbaseKey  string
	BrowserbasePID  string
	Integrations    bool
	Telegram        bool
	Projects        bool
	Directive       string
}

type providerOption struct {
	Name                 string
	Label                string
	EnvVar               string
	Slug, Auth, Field    string
	Large, Medium, Small string
}

var providers = []providerOption{
	{Name: "fireworks", Label: "Fireworks", EnvVar: "FIREWORKS_API_KEY", Slug: "fireworks", Auth: "bearer", Field: "token"},
	{Name: "anthropic", Label: "Anthropic (Claude)", EnvVar: "ANTHROPIC_API_KEY", Slug: "anthropic-api", Auth: "api_key", Field: "api_key", Large: "claude-sonnet-4-6", Medium: "claude-haiku-4-5-20251001", Small: "claude-haiku-4-5-20251001"},
	{Name: "openai", Label: "OpenAI (GPT-5.4 mini)", EnvVar: "OPENAI_API_KEY", Slug: "openai-api", Auth: "bearer", Field: "token", Large: "gpt-5.4-mini", Medium: "gpt-5.4-mini", Small: "gpt-5.4-mini"},
	{Name: "google", Label: "Google (Gemini)", EnvVar: "GOOGLE_API_KEY", Slug: "gemini", Auth: "api_key", Field: "api_key"},
}

type setupStep int

const (
	stepMode            setupStep = iota // local vs remote
	stepRemoteURL                        // remote server URL
	stepRemoteAuth                       // login or API key
	stepRemoteLogin                      // email input
	stepRemotePassword                   // password input
	stepRemoteKey                        // API key input
	stepRemoteInstance                   // select instance
	stepProvider                         // local: LLM provider
	stepAPIKey                           // local: API key
	stepCapabilities                     // local: features
	stepBrowserType                      // local: browser type (only if browser enabled)
	stepBrowserbaseKey                   // local: browserbase API key
	stepBrowserbasePID                   // local: browserbase project ID
	stepAccountEmail                     // local: dashboard email
	stepAccountPassword                  // local: dashboard password
	stepDirective                        // local: directive
	stepDone
)

type setupModel struct {
	step      setupStep
	cursor    int
	input     textinput.Model
	config    setupConfig
	width     int
	height    int
	caps      []capOption
	client    *coreClient   // server client for API calls
	aptevaCfg *AptevaConfig // config to update
}

type capOption struct {
	label   string
	key     string
	enabled bool
}

func newSetupModel(client *coreClient, aptevaCfg *AptevaConfig) setupModel {
	ti := textinput.New()
	ti.CharLimit = 500
	ti.Prompt = ""
	ti.Focus()

	startStep := stepMode
	if aptevaCfg.Remote {
		if aptevaCfg.ServerURL != "" {
			startStep = stepRemoteAuth // have URL, need auth
		} else {
			startStep = stepRemoteURL // need URL
		}
	}

	return setupModel{
		step:      startStep,
		config:    setupConfig{Remote: aptevaCfg.Remote, RemoteURL: aptevaCfg.ServerURL},
		input:     ti,
		client:    client,
		aptevaCfg: aptevaCfg,
		caps: []capOption{
			{label: "System tools (exec, web)", key: "tools", enabled: true},
			{label: "Browser (computer use)", key: "browser", enabled: false},
			{label: "Integrations (GitHub, Stripe, 263+ apps)", key: "integrations", enabled: false},
			{label: "Telegram gateway", key: "telegram", enabled: false},
			{label: "Projects (multi-project)", key: "projects", enabled: false},
		},
	}
}

func (m setupModel) accountStep() setupStep {
	if m.aptevaCfg.APIKey != "" {
		return stepDirective
	}
	return stepAccountEmail
}

func (m setupModel) Init() tea.Cmd { return textinput.Blink }

func (m setupModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.input.Width = m.width/2 - 10
		return m, nil

	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c":
			return m, tea.Quit
		case "esc":
			if m.step > stepProvider {
				m.input.Reset()
				switch m.step {
				case stepCapabilities:
					m.step = stepAPIKey
					for i, p := range providers {
						if p.Name == m.config.Provider {
							m.cursor = i
						}
					}
				case stepAccountEmail, stepDirective:
					if m.step == stepDirective && m.aptevaCfg.APIKey == "" {
						m.step = stepAccountPassword
					} else if m.config.Computer && m.config.ComputerType == "browserbase" {
						m.step = stepBrowserbasePID
					} else if m.config.Computer {
						m.step = stepBrowserType
					} else {
						m.step = stepCapabilities
					}
				default:
					m.step--
				}
				return m, nil
			}
			return m, tea.Quit

		case "up", "k":
			if m.step == stepMode || m.step == stepRemoteAuth || m.step == stepProvider || m.step == stepCapabilities || m.step == stepBrowserType {
				if m.cursor > 0 {
					m.cursor--
				}
			}
		case "down", "j":
			if m.step == stepMode && m.cursor < 1 {
				m.cursor++
			}
			if m.step == stepRemoteAuth && m.cursor < 1 {
				m.cursor++
			}
			if m.step == stepBrowserType && m.cursor < 1 {
				m.cursor++
			}
			if m.step == stepProvider && m.cursor < len(providers)-1 {
				m.cursor++
			}
			if m.step == stepCapabilities && m.cursor < len(m.caps)-1 {
				m.cursor++
			}

		case " ":
			if m.step == stepCapabilities {
				m.caps[m.cursor].enabled = !m.caps[m.cursor].enabled
			}

		case "enter":
			switch m.step {
			case stepMode:
				if m.cursor == 0 {
					// Local
					m.config.Remote = false
					m.step = stepProvider
					m.cursor = 0
				} else {
					// Remote
					m.config.Remote = true
					m.step = stepRemoteURL
					m.input.SetValue("")
				}
				return m, nil

			case stepRemoteURL:
				url := strings.TrimSpace(m.input.Value())
				if url != "" {
					// Add https:// if no scheme
					if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
						url = "https://" + url
					}
					m.config.RemoteURL = strings.TrimRight(url, "/")
					m.input.SetValue("")
					m.step = stepRemoteAuth
					m.cursor = 0
				}
				return m, nil

			case stepRemoteAuth:
				if m.cursor == 0 {
					// Login
					m.step = stepRemoteLogin
					m.input.SetValue("")
				} else {
					// API key
					m.step = stepRemoteKey
					m.input.SetValue("")
				}
				return m, nil

			case stepRemoteLogin:
				email := strings.TrimSpace(m.input.Value())
				if email != "" {
					m.config.RemoteEmail = email
					m.input.SetValue("")
					m.step = stepRemotePassword
				}
				return m, nil

			case stepRemotePassword:
				pass := m.input.Value()
				if pass != "" {
					m.config.RemotePass = pass
					m.input.SetValue("")
					m.step = stepDone
					return m, tea.Quit
				}
				return m, nil

			case stepRemoteKey:
				key := strings.TrimSpace(m.input.Value())
				if key != "" {
					m.config.RemoteAPIKey = key
					m.input.SetValue("")
					m.step = stepDone
					return m, tea.Quit
				}
				return m, nil

			case stepProvider:
				p := providers[m.cursor]
				m.config.Provider = p.Name
				m.input.SetValue("")
				m.step = stepAPIKey
				return m, nil

			case stepAPIKey:
				key := strings.TrimSpace(m.input.Value())
				if key == "" {
					key = strings.TrimSpace(os.Getenv(providers[m.cursor].EnvVar))
				}
				if key != "" {
					m.config.APIKey = key
					m.input.SetValue("")
					m.step = stepCapabilities
					m.cursor = 0
				}
				return m, nil

			case stepCapabilities:
				m.config.Computer = false
				for _, c := range m.caps {
					switch c.key {
					case "tools":
						m.config.Tools = c.enabled
					case "browser":
						m.config.Computer = c.enabled
					case "integrations":
						m.config.Integrations = c.enabled
					case "telegram":
						m.config.Telegram = c.enabled
					case "projects":
						m.config.Projects = c.enabled
					}
				}
				m.input.SetValue("")
				if m.config.Computer {
					m.step = stepBrowserType
					m.cursor = 0
				} else {
					m.step = m.accountStep()
				}
				return m, nil

			case stepBrowserType:
				if m.cursor == 0 {
					m.config.ComputerType = "local"
					m.step = m.accountStep()
				} else {
					m.config.ComputerType = "browserbase"
					m.input.SetValue("")
					m.step = stepBrowserbaseKey
				}
				return m, nil

			case stepBrowserbaseKey:
				key := strings.TrimSpace(m.input.Value())
				if key != "" {
					m.config.BrowserbaseKey = key
					m.input.SetValue("")
					m.step = stepBrowserbasePID
				}
				return m, nil

			case stepBrowserbasePID:
				pid := strings.TrimSpace(m.input.Value())
				if pid != "" {
					m.config.BrowserbasePID = pid
					m.input.SetValue("")
					m.step = m.accountStep()
				}
				return m, nil

			case stepAccountEmail:
				username := strings.TrimSpace(m.input.Value())
				if username == "" {
					username = "admin"
				}
				// Store the literal username. The server's /auth/register
				// accepts any non-empty string — it doesn't require an @.
				// Previously we appended "@local" which mismatched what
				// users then typed on the dashboard login form (labeled
				// "Username") and broke UI login for fresh installs.
				m.config.AccountEmail = username
				m.input.SetValue("")
				m.step = stepAccountPassword
				return m, nil

			case stepAccountPassword:
				pass := m.input.Value()

				if len(pass) < 8 || strings.TrimSpace(pass) == "" {
					// Don't advance — password too short
					return m, nil
				}
				m.config.AccountPassword = pass
				m.input.SetValue("")
				m.step = stepDirective
				return m, nil

			case stepDirective:
				directive := strings.TrimSpace(m.input.Value())
				if directive == "" {
					directive = "You are a helpful assistant. Respond to user messages and help with any task."
				}
				m.config.Directive = directive
				m.step = stepDone

				return m, tea.Quit
			}
		}
	}

	if m.step == stepAPIKey || m.step == stepDirective || m.step == stepRemoteURL || m.step == stepRemoteLogin || m.step == stepRemotePassword || m.step == stepRemoteKey || m.step == stepAccountEmail || m.step == stepAccountPassword || m.step == stepBrowserbaseKey || m.step == stepBrowserbasePID {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m setupModel) View() string {
	switch m.step {
	case stepAPIKey, stepBrowserbaseKey, stepAccountPassword, stepRemotePassword, stepRemoteKey:
		m.input.EchoMode = textinput.EchoPassword
		m.input.EchoCharacter = '•'
	}

	if m.width == 0 {
		return ""
	}

	accent := lipgloss.NewStyle().Foreground(lipgloss.Color("208"))
	primary := lipgloss.NewStyle().Foreground(lipgloss.Color("208"))
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("94"))
	selected := lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)

	boxW := m.width * 60 / 100
	if boxW < 50 {
		boxW = m.width - 4
	}
	innerW := boxW - 4

	var title string
	var lines []string

	switch m.step {
	case stepMode:
		title = "SETUP"
		modeOptions := []string{"Start locally", "Connect to remote server"}
		lines = append(lines, "")
		for i, opt := range modeOptions {
			if i == m.cursor {
				lines = append(lines, selected.Render("  > "+opt))
			} else {
				lines = append(lines, primary.Render("    "+opt))
			}
		}
		lines = append(lines, "")
		lines = append(lines, dim.Render("  ↑↓ to select · enter to confirm"))

	case stepRemoteURL:
		title = "REMOTE SERVER"
		lines = append(lines, "")
		lines = append(lines, dim.Render("  Enter the server URL:"))
		lines = append(lines, "")
		lines = append(lines, "  "+accent.Render("URL: ")+m.input.View())
		lines = append(lines, "")
		lines = append(lines, dim.Render("  e.g. agents.example.com"))
		lines = append(lines, dim.Render("  enter to confirm · esc to go back"))

	case stepRemoteAuth:
		title = "AUTHENTICATE"
		authOptions := []string{"Login with email/password", "Use API key"}
		lines = append(lines, "")
		for i, opt := range authOptions {
			if i == m.cursor {
				lines = append(lines, selected.Render("  > "+opt))
			} else {
				lines = append(lines, primary.Render("    "+opt))
			}
		}
		lines = append(lines, "")
		lines = append(lines, dim.Render("  ↑↓ to select · enter to confirm"))

	case stepRemoteLogin:
		title = "LOGIN"
		lines = append(lines, "")
		lines = append(lines, dim.Render("  Enter your email:"))
		lines = append(lines, "")
		lines = append(lines, "  "+accent.Render("Email: ")+m.input.View())
		lines = append(lines, "")
		lines = append(lines, dim.Render("  enter to confirm · esc to go back"))

	case stepRemotePassword:
		title = "LOGIN"
		lines = append(lines, "")
		lines = append(lines, dim.Render("  Enter your password:"))
		lines = append(lines, "")
		lines = append(lines, "  "+accent.Render("Password: ")+m.input.View())
		lines = append(lines, "")
		lines = append(lines, dim.Render("  enter to confirm · esc to go back"))

	case stepRemoteKey:
		title = "API KEY"
		lines = append(lines, "")
		lines = append(lines, dim.Render("  Paste your API key:"))
		lines = append(lines, "")
		lines = append(lines, "  "+accent.Render("Key: ")+m.input.View())
		lines = append(lines, "")
		lines = append(lines, dim.Render("  enter to confirm · esc to go back"))

	case stepProvider:
		title = "LLM PROVIDER"
		lines = append(lines, "")
		lines = append(lines, dim.Render("  Select your LLM provider:"))
		lines = append(lines, "")
		for i, p := range providers {
			if i == m.cursor {
				lines = append(lines, selected.Render("  > "+p.Label))
			} else {
				lines = append(lines, primary.Render("    "+p.Label))
			}
		}
		lines = append(lines, "")
		lines = append(lines, dim.Render("  ↑↓ to select · enter to confirm · esc to quit"))

	case stepAPIKey:
		p := providers[m.cursor]
		title = strings.ToUpper(m.config.Provider) + " API KEY"
		lines = append(lines, "")
		lines = append(lines, dim.Render("  Paste your API key below."))
		lines = append(lines, dim.Render("  Press Enter to use "+p.EnvVar+"."))
		lines = append(lines, "")
		lines = append(lines, "  "+accent.Render("API key: ")+m.input.View())
		lines = append(lines, "")
		lines = append(lines, dim.Render("  enter to confirm · esc to go back"))

	case stepCapabilities:
		title = "CAPABILITIES"
		lines = append(lines, "")
		lines = append(lines, dim.Render("  What should the agent be able to do?"))
		lines = append(lines, "")
		for i, c := range m.caps {
			check := "[ ]"
			if c.enabled {
				check = "[x]"
			}
			if i == m.cursor {
				lines = append(lines, selected.Render("  > "+check+" "+c.label))
			} else {
				lines = append(lines, primary.Render("    "+check+" "+c.label))
			}
		}
		lines = append(lines, "")
		lines = append(lines, dim.Render("  ↑↓ move · space toggle · enter to confirm"))

	case stepBrowserType:
		title = "BROWSER TYPE"
		lines = append(lines, "")
		lines = append(lines, dim.Render("  How should the agent control a browser?"))
		lines = append(lines, "")
		browserOptions := []string{"Local Chrome (uses your installed browser)", "Browserbase (cloud browser, needs API key)"}
		for i, opt := range browserOptions {
			if i == m.cursor {
				lines = append(lines, selected.Render("  > "+opt))
			} else {
				lines = append(lines, primary.Render("    "+opt))
			}
		}
		lines = append(lines, "")
		lines = append(lines, dim.Render("  ↑↓ to select · enter to confirm · esc to go back"))

	case stepBrowserbaseKey:
		title = "BROWSERBASE API KEY"
		lines = append(lines, "")
		lines = append(lines, dim.Render("  Paste your Browserbase API key:"))
		lines = append(lines, "")
		lines = append(lines, "  "+accent.Render("API key: ")+m.input.View())
		lines = append(lines, "")
		lines = append(lines, dim.Render("  From browserbase.com/settings"))
		lines = append(lines, dim.Render("  enter to confirm · esc to go back"))

	case stepBrowserbasePID:
		title = "BROWSERBASE PROJECT"
		lines = append(lines, "")
		lines = append(lines, dim.Render("  Paste your Browserbase project ID:"))
		lines = append(lines, "")
		lines = append(lines, "  "+accent.Render("Project ID: ")+m.input.View())
		lines = append(lines, "")
		lines = append(lines, dim.Render("  enter to confirm · esc to go back"))

	case stepAccountEmail:
		title = "DASHBOARD ACCOUNT"
		lines = append(lines, "")
		lines = append(lines, dim.Render("  Create a login for the web dashboard."))
		lines = append(lines, dim.Render("  Dashboard: http://localhost:5280"))
		lines = append(lines, "")
		lines = append(lines, "  "+accent.Render("Username: ")+m.input.View())
		lines = append(lines, "")
		lines = append(lines, dim.Render("  (default: admin)"))
		lines = append(lines, dim.Render("  enter to confirm · esc to go back"))

	case stepAccountPassword:
		title = "DASHBOARD PASSWORD"
		lines = append(lines, "")
		lines = append(lines, dim.Render("  Choose a password for "+m.config.AccountEmail))
		lines = append(lines, "")
		lines = append(lines, "  "+accent.Render("Password: ")+m.input.View())
		lines = append(lines, "")
		lines = append(lines, dim.Render("  (minimum 8 characters)"))
		lines = append(lines, dim.Render("  enter to confirm · esc to go back"))

	case stepDirective:
		title = "DIRECTIVE"
		lines = append(lines, "")
		lines = append(lines, dim.Render("  What should the agent do?"))
		lines = append(lines, dim.Render("  (leave empty for general assistant)"))
		lines = append(lines, "")
		lines = append(lines, "  "+accent.Render("> ")+m.input.View())
		lines = append(lines, "")
		lines = append(lines, dim.Render("  enter to confirm · esc to go back"))
	}

	// Render centered box
	titleText := " " + title + " "
	titleLen := lipgloss.Width(titleText)
	topBorder := dim.Render("┌") + accent.Render(titleText) + dim.Render(strings.Repeat("─", max(0, innerW+2-titleLen))) + dim.Render("┐")
	bottomBorder := dim.Render("└" + strings.Repeat("─", innerW+2) + "┘")

	var contentLines []string
	for _, line := range lines {
		if lipgloss.Width(line) > innerW {
			line = truncateToWidth(line, innerW)
		}
		pad := innerW - lipgloss.Width(line)
		if pad < 0 {
			pad = 0
		}
		contentLines = append(contentLines, dim.Render("│ ")+line+strings.Repeat(" ", pad)+dim.Render(" │"))
	}
	for len(contentLines) < 8 {
		contentLines = append(contentLines, dim.Render("│ ")+strings.Repeat(" ", innerW)+dim.Render(" │"))
	}

	topPad := (m.height - len(contentLines) - 4) / 2
	leftPad := (m.width - boxW - 2) / 2
	if leftPad < 0 {
		leftPad = 0
	}
	indent := strings.Repeat(" ", leftPad)

	var out []string
	for i := 0; i < topPad-2; i++ {
		out = append(out, "")
	}
	out = append(out, indent+accent.Bold(true).Render("  APTEVA"))
	out = append(out, "")
	out = append(out, indent+topBorder)
	for _, cl := range contentLines {
		out = append(out, indent+cl)
	}
	out = append(out, indent+bottomBorder)
	for len(out) < m.height {
		out = append(out, "")
	}
	return strings.Join(out[:m.height], "\n")
}

func getProviderByName(name string) *providerOption {
	for _, p := range providers {
		if p.Name == name {
			return &p
		}
	}
	return nil
}

// needsSetup returns true if no instance has been created yet.
func needsSetup(corePath string) bool {
	cfg := loadAptevaConfig()
	return cfg.InstanceID == 0
}

var errSetupCancelled = errors.New("setup cancelled")

// runSetup runs the onboarding wizard.
func runSetup(client *coreClient, aptevaCfg *AptevaConfig) error {
	m := newSetupModel(client, aptevaCfg)
	p := tea.NewProgram(m, tea.WithAltScreen())
	finalModel, err := p.Run()
	if err != nil {
		return err
	}
	sm, ok := finalModel.(setupModel)
	if !ok || sm.step != stepDone {
		return errSetupCancelled
	}
	if sm.config.Remote {
		return sm.applyRemote()
	}
	return sm.applyConfig()
}
