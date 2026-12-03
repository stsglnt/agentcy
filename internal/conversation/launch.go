package conversation

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/fresh"
	"github.com/witseko/agentcy/internal/wire"
)

// workerNotReady is the answer to a launch while the fresh-run worker reconciles the
// runs of an earlier daemon at start, as in Python.
const workerNotReady = "Fresh-run worker is reconciling earlier runs. Retry shortly"

// pluginNotConfigured is the answer to a launch of a plugin that plugins.json lacks.
const pluginNotConfigured = "Fresh-run plugin is not configured"

// The answers to a launch in a conversation whose project folder is unknown or gone.
const (
	noProjectFolder      = "This conversation has no project folder"
	missingProjectFolder = "The conversation's project folder no longer exists: %s"
	foreignProjectFolder = "The conversation's project folder now belongs to another project: %s"
)

const selectConversationDirectory = `SELECT conversation.directory FROM conversation WHERE conversation.id = ?`

// storedDirectory reads the project folder that a conversation recorded at create, which
// is NULL when the creator had none.
func storedDirectory(ctx context.Context, tx *sql.Tx, room string) (sql.NullString, error) {
	var directory sql.NullString
	err := tx.QueryRowContext(ctx, selectConversationDirectory, room).Scan(&directory)
	return directory, err
}

// launchDirectory returns the stored project folder that a fresh run starts in. It
// rejects the launch when the conversation has none, the folder is gone, or the path now
// resolves to a folder of another store (for example a symlink put in its place).
func (handler *Handler) launchDirectory(stored sql.NullString, workspace string) (string, error) {
	if !stored.Valid {
		return "", reject(noProjectFolder)
	}
	info, err := os.Stat(stored.String)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.IsDir()) {
		return "", rejectf(missingProjectFolder, stored.String)
	}
	if err != nil {
		return "", err
	}
	key, err := handler.workspaceKeys.Key(stored.String)
	if err != nil {
		return "", err
	}
	if key != workspace {
		return "", rejectf(foreignProjectFolder, stored.String)
	}
	return stored.String, nil
}

// pluginSettings loads plugins.json; its errors reach the client as Python's do.
func (handler *Handler) pluginSettings() (*fresh.Settings, error) {
	settings, err := handler.plugins.Load()
	if err != nil {
		return nil, reject(err.Error())
	}
	return settings, nil
}

// pluginNames lists each configured plugin's name and model, sorted by name, without
// commands, environment or caps.
func (handler *Handler) pluginNames() (wire.Value, error) {
	settings, err := handler.pluginSettings()
	if err != nil {
		return wire.Value{}, err
	}
	names := []wire.Value{}
	if settings != nil {
		for _, plugin := range settings.Plugins {
			entry := wire.NewObject()
			entry.Set("name", wire.TextValue(plugin.Name))
			entry.Set("model", wire.TextValue(plugin.Model))
			names = append(names, entry)
		}
	}
	return singleField("plugins", wire.ListValue(names)), nil
}

// configuredPlugin resolves a plugin by name from plugins.json.
func (handler *Handler) configuredPlugin(name string) (*fresh.Plugin, error) {
	settings, err := handler.pluginSettings()
	if err != nil {
		return nil, err
	}
	if settings == nil || settings.Find(name) == nil {
		return nil, reject(pluginNotConfigured)
	}
	return settings.Find(name), nil
}

// memberPlugins lists the plugins for an active lead of an open conversation.
func (handler *Handler) memberPlugins(ctx context.Context, request *wire.Plugins) (core.Outcome, error) {
	_, err := handler.readResult(ctx, request.Workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		_, err := launchAuthority(ctx, tx, request.Token)
		return wire.Value{}, err
	})
	if err != nil {
		return core.Outcome{}, err
	}
	result, err := handler.pluginNames()
	return core.Outcome{Result: result}, err
}

// launch binds a requested worker to the conversation's project folder, queues the
// committed assignment and hands its join code to the worker (Core.launch in core.py).
// The request's directory is ignored.
func (handler *Handler) launch(ctx context.Context, request *wire.Launch, now int64) (core.Outcome, error) {
	var stored sql.NullString
	_, err := handler.readResult(ctx, request.Workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		member, err := launchAuthority(ctx, tx, request.Token)
		if err != nil {
			return wire.Value{}, err
		}
		stored, err = storedDirectory(ctx, tx, member.Room)
		return wire.Value{}, err
	})
	if err != nil {
		return core.Outcome{}, err
	}
	if !handler.freshRunsReady() {
		return core.Outcome{}, reject(workerNotReady)
	}
	directory, err := handler.launchDirectory(stored, request.Workspace)
	if err != nil {
		return core.Outcome{}, err
	}
	plugin, err := handler.configuredPlugin(request.Plugin)
	if err != nil {
		return core.Outcome{}, err
	}
	var queued queuedLaunch
	_, err = handler.writeResult(ctx, request.Workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		member, err := launchAuthority(ctx, tx, request.Token)
		if err != nil {
			return wire.Value{}, err
		}
		queued, err = queueAssignment(ctx, tx, member, queueRequest{
			workspace: request.Workspace, name: request.Name, plugin: request.Plugin,
			timeout: plugin.TimeoutSeconds, model: plugin.Model, mcpTask: request.McpTask,
			relaunch: request.Relaunch,
		}, now)
		return wire.Value{}, err
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return handler.dispatch(request.Workspace, directory, plugin, queued), nil
}

// operatorLaunch queues a fresh run for the human through the same dispatch path as a
// lead's launch (Core.operator_launch). The run starts in the conversation's project
// folder, not in the request's checkout. The caller has found the store that holds the
// conversation and checked that it exists.
func (handler *Handler) operatorLaunch(ctx context.Context, workspace string, request *wire.OperatorLaunch, now int64) (core.Outcome, error) {
	if !handler.freshRunsReady() {
		return core.Outcome{}, reject(workerNotReady)
	}
	plugin, err := handler.configuredPlugin(request.Plugin)
	if err != nil {
		return core.Outcome{}, err
	}
	var queued queuedLaunch
	var directory string
	_, err = handler.writeResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		var queueErr error
		queued, queueErr = operatorQueue(ctx, tx, request, queueRequest{
			workspace: workspace, name: request.Name, plugin: request.Plugin,
			timeout: plugin.TimeoutSeconds, model: plugin.Model, relaunch: request.Relaunch,
		}, now)
		if queueErr != nil {
			return wire.Value{}, queueErr
		}
		stored, readErr := storedDirectory(ctx, tx, request.Conversation)
		if readErr != nil {
			return wire.Value{}, readErr
		}
		// A rejection here rolls the queued assignment back.
		directory, readErr = handler.launchDirectory(stored, workspace)
		return wire.Value{}, readErr
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return handler.dispatch(workspace, directory, plugin, queued), nil
}

// dispatch hands a newly committed assignment and its join code to the worker and wakes
// the room. A repeated launch of an existing assignment dispatches nothing (Core.dispatch).
func (handler *Handler) dispatch(workspace, directory string, plugin *fresh.Plugin, queued queuedLaunch) core.Outcome {
	outcome := core.Outcome{Result: queued.result}
	if queued.code == "" {
		return outcome
	}
	assignmentID, _ := queued.result.Get("assignment_id")
	handler.freshRuns.Dispatch(fresh.Dispatch{
		Workspace: workspace,
		Plugin:    *plugin,
		Start: fresh.StartArguments{
			AssignmentID: assignmentID.Text, Workspace: directory, BridgeHome: handler.stores.DataDir(),
			JoinCode: queued.code, Model: plugin.Model, TimeoutSeconds: plugin.TimeoutSeconds,
			TokenCap: plugin.TokenCap, CostCapMicroUSD: plugin.CostCapMicroUSD,
		},
	})
	room := core.Room{Workspace: workspace, Conversation: queued.room}
	outcome.Notify = []core.Room{room}
	if queued.revokedMemberID != 0 {
		outcome.RevokeSessions = []core.SessionTarget{{Room: room, MemberID: queued.revokedMemberID}}
	}
	return outcome
}

// freshRunsReady reports whether the worker accepts launches. A handler without a
// worker never does.
func (handler *Handler) freshRunsReady() bool {
	return handler.freshRuns != nil && handler.freshRuns.Ready()
}

// wakeFreshRuns tells the worker that a write to the workspace may have stopped a run.
func (handler *Handler) wakeFreshRuns(workspace string) {
	if handler.freshRuns != nil {
		handler.freshRuns.Wake(workspace)
	}
}

// storeExists reports whether a workspace has a store, without creating one.
func (handler *Handler) storeExists(workspace string) bool {
	return handler.stores.Exists(workspace)
}
