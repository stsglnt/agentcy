package main

// This file implements `agentcy stores`, which lists each store with its project folder,
// so a database file in the stores directory can be traced back to its repository.

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/witseko/agentcy/internal/wire"
)

// storesUsage is the usage line of `agentcy stores`.
const storesUsage = "usage: agentcy stores"

// storeTimeLayout is how the command prints the last activity, in local time.
const storeTimeLayout = "2006-01-02 15:04"

// storeEntry is one store of the operator_stores result.
type storeEntry struct {
	Key           string  `json:"key"`
	Directory     *string `json:"directory"`
	Conversations int64   `json:"conversations"`
	LastActivity  *int64  `json:"last_activity"`
}

// storeList is the operator_stores result, the most recently active store first.
type storeList struct {
	Stores []storeEntry `json:"stores"`
}

// runStores prints the stores of the core, starting the core when it is not running.
func runStores(arguments []string) int {
	if len(arguments) == 1 && (arguments[0] == "-h" || arguments[0] == "--help") {
		fmt.Println(storesUsage)
		return 0
	}
	if len(arguments) > 0 {
		fmt.Fprintf(os.Stderr, "%s\nagentcy stores: error: unrecognized arguments: %s\n", storesUsage, strings.Join(arguments, " "))
		return exitUsage
	}
	connection, err := connectCore(context.Background())
	if err != nil {
		return fail(fmt.Errorf("Cannot start the bridge core: %v", err))
	}
	connection.Close()
	dataDir, err := coreDataDir()
	if err != nil {
		return fail(err)
	}
	home, _ := os.UserHomeDir()
	if err := printStores(context.Background(), wire.NewOperatorClient(dataDir), home, os.Stdout); err != nil {
		return fail(err)
	}
	return 0
}

// printStores asks the core for the stores and prints them as an aligned table in the
// core's order. home, when set, is shown as "~" at the start of a folder.
func printStores(ctx context.Context, client operatorCaller, home string, output io.Writer) error {
	var listed storeList
	if err := client.Call(ctx, "operator_stores", struct{}{}, &listed); err != nil {
		return err
	}
	if len(listed.Stores) == 0 {
		_, err := fmt.Fprintln(output, "No stores yet. A store appears when a chat creates its first conversation.")
		return err
	}
	table := tabwriter.NewWriter(output, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "KEY\tFOLDER\tCHATS\tLAST ACTIVITY")
	for _, entry := range listed.Stores {
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", entry.Key, storeFolder(entry.Directory, home),
			strconv.FormatInt(entry.Conversations, 10), storeActivity(entry.LastActivity))
	}
	return table.Flush()
}

// storeFolder shows a project folder with the home directory as "~", or "no folder".
func storeFolder(directory *string, home string) string {
	if directory == nil {
		return "no folder"
	}
	if home != "" && home != "/" {
		if *directory == home {
			return "~"
		}
		if rest, found := strings.CutPrefix(*directory, home+"/"); found {
			return "~/" + rest
		}
	}
	return *directory
}

// storeActivity shows a Unix time in local time, or "never" for an empty store.
func storeActivity(unix *int64) string {
	if unix == nil {
		return "never"
	}
	return time.Unix(*unix, 0).Format(storeTimeLayout)
}
