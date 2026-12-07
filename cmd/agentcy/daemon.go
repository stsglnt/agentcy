package main

import (
	"context"
	"errors"
	"log"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/witseko/agentcy/internal/conversation"
	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/files"
	"github.com/witseko/agentcy/internal/fresh"
	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/station"
)

// runCore serves the core daemon: `agentcy core`. It is the port of main in
// the former Python core's mcp/core.py and takes no arguments; AGENTCY_HOME selects the data
// directory. Log lines go to standard error, which the starting shim sends to core.log.
func runCore(arguments []string) int {
	if len(arguments) != 0 {
		return fail(errors.New("agentcy core takes no arguments"))
	}
	home, homeSet := os.LookupEnv(paths.HomeVariable)
	dataDir, err := paths.DataDir(home, homeSet)
	if err != nil {
		return fail(err)
	}
	logger := log.New(os.Stderr, "agentcy core: ", log.LstdFlags)
	fileStore, err := files.Open(dataDir)
	if err != nil {
		return fail(err)
	}
	shared := conversation.NewShared(dataDir, logger)
	shared.Version = version
	shared.Files = fileStore
	worker := fresh.NewWorker(fresh.WorkerConfig{
		Store:    conversation.NewAssignmentStore(shared),
		Provider: &fresh.Client{DataDir: dataDir, Binary: ownExecutable()},
		Plugins:  shared.Plugins.Plugin,
		Logger:   logger,
	})
	handler := conversation.NewHandler(shared, os.Environ(), worker)
	stationSettings := stationSettingsLoader(station.NewSettingsFile(dataDir), logger)
	manager := station.NewManager(stationSettings, station.NewSystemSampler(), runtime.NumCPU())
	runErr := core.Run(context.Background(), handler, core.Options{
		DataDir: dataDir, Version: version, Log: os.Stderr, Background: coreInBackground(worker, fileStore, logger),
		Station: manager,
	})
	if err := errors.Join(runErr, shared.Stores.Close()); err != nil {
		return fail(err)
	}
	return 0
}

// fileSweepInterval is the time between two sweeps of the shared files.
const fileSweepInterval = time.Hour

// coreInBackground runs the daemon's background work once it holds the lock: the
// fresh-run worker and the hourly sweep of the shared files. It returns when both stop.
func coreInBackground(worker *fresh.Worker, fileStore *files.Store, logger *log.Logger) func(ctx context.Context, wake func(core.Room)) {
	freshRuns := freshRunsInBackground(worker)
	return func(ctx context.Context, wake func(core.Room)) {
		swept := make(chan struct{})
		go func() {
			defer close(swept)
			sweepFiles(ctx, fileStore, logger, fileSweepInterval)
		}()
		freshRuns(ctx, wake)
		<-swept
	}
}

// sweepFiles sweeps the shared files at once and then every interval until ctx ends.
func sweepFiles(ctx context.Context, fileStore *files.Store, logger *log.Logger, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		sweepFilesOnce(fileStore, logger, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sweepFilesOnce deletes the expired shared files and the stale uploads and logs only
// their counts: never a name, a path or an error that could hold one.
func sweepFilesOnce(fileStore *files.Store, logger *log.Logger, now time.Time) {
	counts, err := fileStore.Sweep(now)
	if err != nil {
		logger.Print("Shared file sweep failed for some files")
	}
	if counts.Blobs > 0 || counts.Uploads > 0 {
		logger.Printf("Deleted %d expired shared files and %d stale uploads", counts.Blobs, counts.Uploads)
	}
}

// freshRunsInBackground adapts the fresh-run worker to the daemon's background hook.
func freshRunsInBackground(worker *fresh.Worker) func(ctx context.Context, wake func(core.Room)) {
	return func(ctx context.Context, wake func(core.Room)) {
		worker.Run(ctx, func(workspace, room string) {
			wake(core.Room{Workspace: workspace, Conversation: room})
		})
	}
}

// stationSettingsLoader reads station.json on every call. An unsafe or invalid file gives
// the defaults (nil) and is logged once, with a fixed text, until a later load succeeds.
func stationSettingsLoader(file *station.SettingsFile, logger *log.Logger) func() *station.Settings {
	var mutex sync.Mutex
	failing := false
	return func() *station.Settings {
		settings, err := file.Load()
		mutex.Lock()
		defer mutex.Unlock()
		if err != nil {
			if !failing {
				logger.Print("Ignoring invalid station configuration")
			}
			failing = true
			return nil
		}
		failing = false
		return settings
	}
}
