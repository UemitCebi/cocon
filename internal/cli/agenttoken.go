package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

// mcpClients are the clients `agent-token create --client` prints a
// configuration for (docs/guides/agents-mcp.md has the same snippets).
var mcpClients = []string{"claude-code", "cursor", "vscode", "windsurf", "codex", "generic"}

// agentTokenEnv is the environment variable the printed configurations read
// the agent token from, so it never has to go into a committed file.
// COCON_TOKEN is the CLI's personal token and stays separate.
const agentTokenEnv = "COCON_AGENT_TOKEN"

func newAgentTokenCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agent-token",
		Short: "Issue, list and revoke agent tokens for MCP clients",
	}
	cmd.AddCommand(newAgentTokenCreateCmd(), newAgentTokenListCmd(), newAgentTokenRevokeCmd())
	return cmd
}

type agentTokenFlags struct {
	repoFlags
	name, expires, client    string
	capabilities, workflows  []string
	actTypes, actCredentials []string
}

func newAgentTokenCreateCmd() *cobra.Command {
	var f agentTokenFlags
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Issue an agent token for a project and print MCP client configurations",
		Long: `Create issues an agent token (cca_…) for one project with the given
capabilities (ADR 0029) and prints it once, with ready-to-paste MCP
configurations for Claude Code, Cursor, VS Code, Windsurf, Codex and
generic Streamable HTTP clients. The configurations read the token from
$` + agentTokenEnv + ` where the client supports it.

Capabilities: invoke (run published workflows, optionally only --workflow),
diagnose (read workflows and executions), author (diagnose plus deploy
drafts and run fixtures), act (run single nodes, limited by --act-type and
--act-credential). The token can never do more than your own role.

  cocon agent-token create --project default --capability author
  cocon agent-token create --capability invoke --workflow billing/sync --expires 30d --client claude-code`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runAgentTokenCreate(cmd, f)
		},
	}
	f.add(cmd, true)
	fl := cmd.Flags()
	fl.StringSliceVarP(&f.capabilities, "capability", "c", nil, "invoke, diagnose, author or act (repeat or comma-separate)")
	fl.StringVar(&f.name, "name", "", `token name (default "agent on <hostname>")`)
	fl.StringVar(&f.expires, "expires", "90d", "lifetime, e.g. 30d or 12h, or never")
	fl.StringSliceVar(&f.workflows, "workflow", nil, "limit invoke to these workflows (key, name or ID)")
	fl.StringSliceVar(&f.actTypes, "act-type", nil, "node types act may run, e.g. http.request@1")
	fl.StringSliceVar(&f.actCredentials, "act-credential", nil, "credential names act may use")
	fl.StringVar(&f.client, "client", "all", "configuration to print: all, "+strings.Join(mcpClients, ", ")+" or none")
	_ = cmd.MarkFlagRequired("capability")
	return cmd
}

// projectFromManifest returns --project or the project in ./cocon.json.
func projectFromManifest(flag string) string {
	if flag != "" {
		return flag
	}
	raw, err := os.ReadFile(manifestFile)
	if err != nil {
		return ""
	}
	var m Manifest
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	return m.Project
}

func runAgentTokenCreate(cmd *cobra.Command, f agentTokenFlags) error {
	ctx := cmd.Context()
	if f.client != "all" && f.client != "none" && !slices.Contains(mcpClients, f.client) {
		return fmt.Errorf("unknown --client %q (all, %s or none)", f.client, strings.Join(mcpClients, ", "))
	}
	expiresAt, err := parseExpiry(f.expires, time.Now())
	if err != nil {
		return err
	}
	c, err := newAPIClient(f.url)
	if err != nil {
		return err
	}
	pid, err := c.projectID(ctx, projectFromManifest(f.project))
	if err != nil {
		return err
	}
	workflows, err := resolveWorkflows(cmd, c, pid, f.workflows)
	if err != nil {
		return err
	}
	name := f.name
	if name == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = "this machine"
		}
		name = "agent on " + host
	}
	in := map[string]any{"name": name, "capabilities": f.capabilities}
	if len(workflows) > 0 {
		in["workflows"] = workflows
	}
	if len(f.actTypes) > 0 {
		in["actTypes"] = f.actTypes
	}
	if len(f.actCredentials) > 0 {
		in["actCredentials"] = f.actCredentials
	}
	if expiresAt != nil {
		in["expiresAt"] = expiresAt.Format(time.RFC3339)
	}
	var created map[string]any
	if err := c.do(ctx, "POST", "/v1/projects/"+url.PathEscape(pid)+"/agent-tokens", in, &created); err != nil {
		return err
	}
	mcpURL := c.base + "/mcp"
	token, _ := created["token"].(string)
	w := cmd.OutOrStdout()
	if f.output == "json" {
		created["mcpUrl"] = mcpURL
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(created)
	}
	exp := "never"
	if expiresAt != nil {
		exp = expiresAt.Format(time.RFC3339)
	}
	fmt.Fprintf(w, "Agent token %q for project %s (%s), expires %s.\n", name, pid, strings.Join(f.capabilities, ", "), exp)
	fmt.Fprintf(w, "Shown once; store it like a password:\n\n  export %s=%s\n\nMCP endpoint: %s\n", agentTokenEnv, token, mcpURL)
	if f.client != "none" {
		printMCPConfigs(w, f.client, mcpURL, token)
	}
	return nil
}

type workflowRef struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
}

// resolveWorkflows turns workflow keys or names into IDs.
func resolveWorkflows(cmd *cobra.Command, c *apiClient, pid string, refs []string) ([]string, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	var list struct {
		Items []workflowRef `json:"items"`
	}
	loaded := false
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		if _, err := uuid.Parse(ref); err == nil {
			ids = append(ids, ref)
			continue
		}
		if !loaded {
			if err := c.do(cmd.Context(), "GET", "/v1/projects/"+url.PathEscape(pid)+"/workflows", nil, &list); err != nil {
				return nil, err
			}
			loaded = true
		}
		i := slices.IndexFunc(list.Items, func(w workflowRef) bool { return w.Key == ref || w.Name == ref })
		if i < 0 {
			return nil, fmt.Errorf("no workflow with key or name %q in the project", ref)
		}
		ids = append(ids, list.Items[i].ID)
	}
	return ids, nil
}

// printMCPConfigs prints the configuration of one client or all of them.
// Clients that can read environment variables get a reference to
// $COCON_AGENT_TOKEN; the others get the token itself.
func printMCPConfigs(w io.Writer, client, mcpURL, token string) {
	section := func(name, where, body string) {
		if client == "all" || client == name {
			fmt.Fprintf(w, "\n# %s — %s\n%s\n", name, where, strings.TrimRight(body, "\n"))
		}
	}
	env := agentTokenEnv
	section("claude-code", "run once (add --scope project to write .mcp.json, which reads $"+env+")",
		fmt.Sprintf(`claude mcp add --transport http cocon %s --header "Authorization: Bearer $%s"`, mcpURL, env))
	section("cursor", "~/.cursor/mcp.json or .cursor/mcp.json",
		fmt.Sprintf(`{
  "mcpServers": {
    "cocon": {
      "url": %q,
      "headers": { "Authorization": "Bearer ${env:%s}" }
    }
  }
}`, mcpURL, env))
	section("vscode", ".vscode/mcp.json (asks for the token once)",
		fmt.Sprintf(`{
  "inputs": [{ "type": "promptString", "id": "cocon-token", "description": "cocon agent token", "password": true }],
  "servers": {
    "cocon": {
      "type": "http",
      "url": %q,
      "headers": { "Authorization": "Bearer ${input:cocon-token}" }
    }
  }
}`, mcpURL))
	section("windsurf", "~/.codeium/windsurf/mcp_config.json, then Refresh in Cascade",
		fmt.Sprintf(`{
  "mcpServers": {
    "cocon": {
      "serverUrl": %q,
      "headers": { "Authorization": "Bearer ${env:%s}" }
    }
  }
}`, mcpURL, env))
	section("codex", "run once (writes ~/.codex/config.toml; Codex reads $"+env+" at start)",
		fmt.Sprintf(`codex mcp add cocon --url %s --bearer-token-env-var %s`, mcpURL, env))
	section("generic", "any Streamable HTTP client",
		fmt.Sprintf("URL:    %s\nHeader: Authorization: Bearer %s", mcpURL, token))
}

func newAgentTokenListCmd() *cobra.Command {
	var f repoFlags
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the project's active agent tokens (yours, or all for project admins)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := newAPIClient(f.url)
			if err != nil {
				return err
			}
			pid, err := c.projectID(cmd.Context(), projectFromManifest(f.project))
			if err != nil {
				return err
			}
			var list struct {
				Items []struct {
					ID           string   `json:"id"`
					Name         string   `json:"name"`
					IssuerEmail  string   `json:"issuerEmail"`
					Capabilities []string `json:"capabilities"`
					ExpiresAt    string   `json:"expiresAt"`
					LastUsedAt   string   `json:"lastUsedAt"`
				} `json:"items"`
			}
			var raw json.RawMessage
			if err := c.do(cmd.Context(), "GET", "/v1/projects/"+url.PathEscape(pid)+"/agent-tokens", nil, &raw); err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if f.output == "json" {
				_, err := fmt.Fprintln(w, string(raw))
				return err
			}
			if err := json.Unmarshal(raw, &list); err != nil {
				return err
			}
			tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tCAPABILITIES\tISSUER\tEXPIRES\tLAST USED")
			for _, t := range list.Items {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.Name, strings.Join(t.Capabilities, ","),
					t.IssuerEmail, orDash(t.ExpiresAt), orDash(t.LastUsedAt))
			}
			return tw.Flush()
		},
	}
	f.add(cmd, true)
	return cmd
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func newAgentTokenRevokeCmd() *cobra.Command {
	var f repoFlags
	cmd := &cobra.Command{
		Use:   "revoke <token-id>",
		Short: "Revoke an agent token (your own, or any as a project admin)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(f.url)
			if err != nil {
				return err
			}
			pid, err := c.projectID(cmd.Context(), projectFromManifest(f.project))
			if err != nil {
				return err
			}
			if err := c.do(cmd.Context(), "DELETE", "/v1/projects/"+url.PathEscape(pid)+"/agent-tokens/"+url.PathEscape(args[0]), nil, nil); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Revoked agent token %s.\n", args[0])
			return nil
		},
	}
	f.add(cmd, true)
	return cmd
}
