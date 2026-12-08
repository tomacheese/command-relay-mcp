package gateway

import (
	"context"
	"encoding/json"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type readQueryInput struct {
	DeviceID string `json:"device_id"`
}

type gitRepositoryInput struct {
	DeviceID       string `json:"device_id"`
	RepositoryPath string `json:"repository_path"`
}

type gitDiffInput struct {
	DeviceID       string `json:"device_id"`
	RepositoryPath string `json:"repository_path"`
	Pathspec       string `json:"pathspec,omitempty"`
	Staged         bool   `json:"staged,omitempty"`
}

type gitLogInput struct {
	DeviceID       string `json:"device_id"`
	RepositoryPath string `json:"repository_path"`
	Pathspec       string `json:"pathspec,omitempty"`
	Limit          int    `json:"limit,omitempty"`
}

type dockerPSInput struct {
	DeviceID   string `json:"device_id"`
	IncludeAll bool   `json:"include_all,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

type dockerContainerInput struct {
	DeviceID  string `json:"device_id"`
	Container string `json:"container"`
}

type dockerLogsInput struct {
	DeviceID  string `json:"device_id"`
	Container string `json:"container"`
	Tail      int    `json:"tail,omitempty"`
	Since     string `json:"since,omitempty"`
	Cursor    string `json:"cursor,omitempty"`
	Order     string `json:"order,omitempty"`
}

type dockerStatsInput struct {
	DeviceID string `json:"device_id"`
	Limit    int    `json:"limit,omitempty"`
}

type systemdUnitInput struct {
	DeviceID string `json:"device_id"`
	Unit     string `json:"unit"`
	Scope    string `json:"scope,omitempty"`
}

type systemdScopeInput struct {
	DeviceID string `json:"device_id"`
	Scope    string `json:"scope,omitempty"`
}

type journalQueryInput struct {
	DeviceID string `json:"device_id"`
	Unit     string `json:"unit,omitempty"`
	Since    string `json:"since,omitempty"`
	Lines    int    `json:"lines,omitempty"`
	Cursor   string `json:"cursor,omitempty"`
	Order    string `json:"order,omitempty"`
	Level    string `json:"level,omitempty"`
	Channel  string `json:"channel,omitempty"`
	Scope    string `json:"scope,omitempty"`
}

type scheduledTasksInput struct {
	DeviceID string `json:"device_id"`
	Limit    int    `json:"limit,omitempty"`
}

type tmuxSessionInput struct {
	DeviceID string `json:"device_id"`
	Session  string `json:"session"`
}

type tmuxCaptureInput struct {
	DeviceID string `json:"device_id"`
	PaneID   string `json:"pane_id"`
	Lines    int    `json:"lines,omitempty"`
	Cursor   string `json:"cursor,omitempty"`
	Order    string `json:"order,omitempty"`
}

type githubRepositoryInput struct {
	DeviceID   string `json:"device_id"`
	Owner      string `json:"owner"`
	Repository string `json:"repository"`
}

type githubNumberInput struct {
	DeviceID   string `json:"device_id"`
	Owner      string `json:"owner"`
	Repository string `json:"repository"`
	Number     int    `json:"number"`
}

func registerReadQueryTools(server *mcp.Server, reg *Registry) {
	addReadQueryTool(server, reg, "git_status", "Read the status of a Git working tree without refreshing its index.", func(in gitRepositoryInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "git_status", RepositoryPath: in.RepositoryPath}
	})
	addReadQueryTool(server, reg, "git_diff", "Read staged or unstaged Git differences, optionally limited to one pathspec.", func(in gitDiffInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "git_diff", RepositoryPath: in.RepositoryPath, Pathspec: in.Pathspec, Staged: in.Staged}
	})
	addReadQueryTool(server, reg, "git_log", "Read up to 200 Git commits (default 20), optionally limited to one pathspec.", func(in gitLogInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "git_log", RepositoryPath: in.RepositoryPath, Pathspec: in.Pathspec, Limit: in.Limit}
	})
	addReadQueryTool(server, reg, "github_repo", "Read public or authorized private repository metadata from github.com. Uses GH_TOKEN or GITHUB_TOKEN when set.", func(in githubRepositoryInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "github_repo", Owner: in.Owner, Repository: in.Repository}
	})
	addReadQueryTool(server, reg, "github_issue", "Read one GitHub issue by repository and issue number. Uses GH_TOKEN or GITHUB_TOKEN when set.", func(in githubNumberInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "github_issue", Owner: in.Owner, Repository: in.Repository, Number: in.Number}
	})
	addReadQueryTool(server, reg, "github_pull_request", "Read one GitHub pull request by repository and number. Uses GH_TOKEN or GITHUB_TOKEN when set.", func(in githubNumberInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "github_pull_request", Owner: in.Owner, Repository: in.Repository, Number: in.Number}
	})
	addReadQueryTool(server, reg, "docker_ps", "List up to 500 Docker containers (default 100) without command, label, or environment details.", func(in dockerPSInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "docker_ps", IncludeAll: in.IncludeAll, Limit: in.Limit}
	})
	addReadQueryTool(server, reg, "docker_inspect", "Read selected status and image fields for one Docker container.", func(in dockerContainerInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "docker_inspect", Container: in.Container}
	})
	addReadQueryTool(server, reg, "docker_logs", "Read up to 500 log lines (default 100, set by tail) from a container, with since as a Go duration no longer than 168h (default 1h). By default returns the newest lines. Set order to oldest, or pass the next_cursor of an earlier result as cursor, to page forward oldest first as one timestamp-ordered stream with stderr merged in; has_more reports that the page was filled.", func(in dockerLogsInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "docker_logs", Container: in.Container, Tail: in.Tail, Since: in.Since, Cursor: in.Cursor, Order: in.Order}
	})
	addReadQueryTool(server, reg, "docker_stats", "Read one resource snapshot of the running Docker containers (stopped containers are not listed). stdout has one tab-separated line per container: id, name, cpu percent, memory usage / limit, memory percent, network I/O received / sent, block I/O read / written, and process count, with values as Docker prints them (for example 20.44% and 153.7MiB / 15.01GiB). limit is 1 to 500 (default 100); lines beyond it are cut and stdout_truncated is set. The snapshot takes a second or two.", func(in dockerStatsInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "docker_stats", Limit: in.Limit}
	})
	addReadQueryTool(server, reg, "docker_compose_ls", "List the running Docker Compose projects. stdout is the JSON array printed by docker compose ls, with Name, Status (for example running(2)) and ConfigFiles (the compose file paths) per project. If the Compose plugin is not installed, exit_code is non-zero and stderr says so.", func(in readQueryInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "docker_compose_ls"}
	})
	addReadQueryTool(server, reg, "systemd_status", "Read selected status fields for one systemd unit. scope is user (default) or system and selects the systemd manager; scope has no effect on a Windows Agent. An Agent that predates scope answers invalid_request when scope is set.", func(in systemdUnitInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "systemd_status", Unit: in.Unit, Scope: in.Scope}
	})
	addReadQueryTool(server, reg, "systemd_units", "List systemd service units. scope is user (default) or system and selects the systemd manager; scope has no effect on a Windows Agent. An Agent that predates scope answers invalid_request when scope is set.", func(in systemdScopeInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "systemd_units", Scope: in.Scope}
	})
	addReadQueryTool(server, reg, "systemd_timers", "List systemd timers (Linux Agents only; a Windows Agent answers unsupported, use scheduled_tasks there). stdout is the text of systemctl list-timers --all without a header: per timer the NEXT, LEFT, LAST and PASSED times, the timer UNIT and the unit it ACTIVATES. scope is user (default) or system. An Agent that predates this tool answers invalid_request: operation is not supported.", func(in systemdScopeInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "systemd_timers", Scope: in.Scope}
	})
	addReadQueryTool(server, reg, "journal_query", "Read up to 500 lines (default 100) of logs from an RFC3339 timestamp within the last 30 days (default 1h ago). unit is optional on every Agent. A Linux Agent reads the journal selected by scope (user by default, or system; reading the system journal needs a user the OS allows to read it, such as one in the adm or systemd-journal group): without unit it returns entries from all units. A Windows Agent reads the Event Log, where scope has no effect: unit matches events whose provider or event data names the service, and channel selects System, Application, Security or Microsoft-Windows-PowerShell/Operational (default System and Application together). level is a journald priority name (emerg, alert, crit, err, warning, notice, info, debug) meaning that priority or more severe, on every Agent. channel is Windows only. By default returns the newest lines. Set order to oldest, or pass the next_cursor of an earlier result as cursor, to page forward oldest first; repeat the same unit, level and channel on every page; has_more reports that the page was filled. A truncated page has no next_cursor: retry with fewer lines.", func(in journalQueryInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "journal_query", Unit: in.Unit, Since: in.Since, Lines: in.Lines, Cursor: in.Cursor, Order: in.Order, Level: in.Level, Channel: in.Channel, Scope: in.Scope}
	})
	addReadQueryTool(server, reg, "scheduled_tasks", "List Windows Task Scheduler tasks (Windows Agents only; other Agents answer unsupported). stdout is JSON: per task name, path, state, enabled, last_run_time and next_run_time (null when the task never ran or has no next run), last_result and last_result_hex. limit is 1 to 1000 (default 500), tasks are sorted by path. visible_count is the number of tasks the Agent's account can see, unreadable_folders and unreadable_tasks count what could not be read, and tasks hidden from the account by ACLs are not counted, so no total is available. Task actions and command lines are never returned. An Agent that predates this tool answers invalid_request: operation is not supported.", func(in scheduledTasksInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "scheduled_tasks", Limit: in.Limit}
	})
	addReadQueryTool(server, reg, "tmux_sessions", "List existing tmux sessions without starting a server.", func(in readQueryInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "tmux_sessions"}
	})
	addReadQueryTool(server, reg, "tmux_panes", "List panes in one existing tmux session.", func(in tmuxSessionInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "tmux_panes", Session: in.Session}
	})
	addReadQueryTool(server, reg, "tmux_capture", "Read up to 500 recent lines (default 100) from one tmux pane ID. Set order to oldest, or pass the next_cursor of an earlier result as cursor, to page forward through the pane history oldest first by row index; has_more is exact. Row indexes shift if tmux evicts or clears history between calls.", func(in tmuxCaptureInput) agent.ReadQueryParams {
		return agent.ReadQueryParams{Operation: "tmux_capture", PaneID: in.PaneID, Lines: in.Lines, Cursor: in.Cursor, Order: in.Order}
	})
}

func addReadQueryTool[In any](server *mcp.Server, reg *Registry, name, description string, toParams func(In) agent.ReadQueryParams) {
	mcp.AddTool(server, &mcp.Tool{
		Name: name, Description: description,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, agent.ReadQueryResult, error) {
		params := toParams(in)
		deviceID := readQueryDeviceID(in)
		raw, err := deviceCall(ctx, reg, deviceID, proto.MethodReadQuery, params)
		if err != nil {
			return nil, agent.ReadQueryResult{}, err
		}
		var result agent.ReadQueryResult
		if err := json.Unmarshal(raw, &result); err != nil {
			return nil, agent.ReadQueryResult{}, err
		}
		return nil, result, nil
	})
}

// readQueryDeviceID extracts the common routing field from the concrete tool
// input without exposing a caller-selectable operation or command string.
func readQueryDeviceID(value any) string {
	switch in := value.(type) {
	case readQueryInput:
		return in.DeviceID
	case gitRepositoryInput:
		return in.DeviceID
	case gitDiffInput:
		return in.DeviceID
	case gitLogInput:
		return in.DeviceID
	case dockerPSInput:
		return in.DeviceID
	case dockerContainerInput:
		return in.DeviceID
	case dockerLogsInput:
		return in.DeviceID
	case dockerStatsInput:
		return in.DeviceID
	case systemdUnitInput:
		return in.DeviceID
	case systemdScopeInput:
		return in.DeviceID
	case journalQueryInput:
		return in.DeviceID
	case scheduledTasksInput:
		return in.DeviceID
	case tmuxSessionInput:
		return in.DeviceID
	case tmuxCaptureInput:
		return in.DeviceID
	case githubRepositoryInput:
		return in.DeviceID
	case githubNumberInput:
		return in.DeviceID
	default:
		return ""
	}
}
