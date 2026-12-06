package main

// This file implements `agentcy station`, which prints the station load: the core budget,
// the runs that hold cores, the queue, the CPU and RAM numbers, and the busiest processes.

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/witseko/agentcy/internal/wire"
)

// stationUsage is the usage line of `agentcy station`.
const stationUsage = "usage: agentcy station"

// stationCPU is the cpu object of operator_station.
type stationCPU struct {
	Load1       float64 `json:"load1"`
	Load5       float64 `json:"load5"`
	LoadPercent int64   `json:"load_percent"`
	// UsedPercent is only present on Linux, after a first reading.
	UsedPercent *int64 `json:"used_percent"`
}

// stationMemory is the memory object of operator_station. A total of 0 means unknown.
type stationMemory struct {
	TotalMB          int64 `json:"total_mb"`
	AvailableMB      int64 `json:"available_mb"`
	AvailablePercent int64 `json:"available_percent"`
	SwapUsedMB       int64 `json:"swap_used_mb"`
	SwapTotalMB      int64 `json:"swap_total_mb"`
}

// stationRunEntry is one run that holds cores.
type stationRunEntry struct {
	Label      string `json:"label"`
	Folder     string `json:"folder"`
	Cores      int64  `json:"cores"`
	AgeSeconds int64  `json:"age_seconds"`
}

// stationQueueEntry is one run that waits for cores.
type stationQueueEntry struct {
	Label          string `json:"label"`
	Folder         string `json:"folder"`
	Cores          int64  `json:"cores"`
	WaitingSeconds int64  `json:"waiting_seconds"`
	Reason         string `json:"reason"`
}

// stationProcess is one row of the process table.
type stationProcess struct {
	PID        int64   `json:"pid"`
	CPUPercent float64 `json:"cpu_percent"`
	MemoryMB   int64   `json:"memory_mb"`
	Command    string  `json:"command"`
}

// stationSnapshot is the operator_station result.
type stationSnapshot struct {
	Cores           int64               `json:"cores"`
	Budget          int64               `json:"budget"`
	Granted         int64               `json:"granted"`
	Queued          int64               `json:"queued"`
	Pressure        string              `json:"pressure"`
	PressureReasons []string            `json:"pressure_reasons"`
	CPU             stationCPU          `json:"cpu"`
	Memory          stationMemory       `json:"memory"`
	Runs            []stationRunEntry   `json:"runs"`
	Queue           []stationQueueEntry `json:"queue"`
	Processes       []stationProcess    `json:"processes"`
}

// runStation prints the station load of the core, starting the core when it is not
// running.
func runStation(arguments []string) int {
	if len(arguments) == 1 && (arguments[0] == "-h" || arguments[0] == "--help") {
		fmt.Println(stationUsage)
		return 0
	}
	if len(arguments) > 0 {
		fmt.Fprintf(os.Stderr, "%s\nagentcy station: error: unrecognized arguments: %s\n", stationUsage, strings.Join(arguments, " "))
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
	if err := printStation(context.Background(), wire.NewOperatorClient(dataDir), home, os.Stdout); err != nil {
		return fail(err)
	}
	return 0
}

// printStation asks the core for the station snapshot and prints a summary line, a CPU
// line, a RAM line, and tables of the runs, the queue, and the processes. home, when
// set, is shown as "~" at the start of a folder.
func printStation(ctx context.Context, client operatorCaller, home string, output io.Writer) error {
	var snapshot stationSnapshot
	if err := client.Call(ctx, "operator_station", struct{}{}, &snapshot); err != nil {
		return err
	}
	fmt.Fprintln(output, stationSummary(snapshot))
	fmt.Fprintln(output, stationCPULine(snapshot))
	fmt.Fprintln(output, stationMemoryLine(snapshot.Memory))
	if err := printStationRuns(output, snapshot.Runs, home); err != nil {
		return err
	}
	if err := printStationQueue(output, snapshot.Queue, home); err != nil {
		return err
	}
	return printStationProcesses(output, snapshot.Processes)
}

// stationSummary is the first line: the cores in use, the queue, and the pressure.
func stationSummary(snapshot stationSnapshot) string {
	pressure := cleanCell(snapshot.Pressure)
	if len(snapshot.PressureReasons) > 0 {
		reasons := make([]string, len(snapshot.PressureReasons))
		for index, reason := range snapshot.PressureReasons {
			reasons[index] = cleanCell(reason)
		}
		pressure += " (" + strings.Join(reasons, ", ") + ")"
	}
	return fmt.Sprintf("STATION  %d of %d cores in use (%d cores in all), %d queued, pressure %s",
		snapshot.Granted, snapshot.Budget, snapshot.Cores, snapshot.Queued, pressure)
}

// stationCPULine shows the load averages and, on Linux, the CPU use.
func stationCPULine(snapshot stationSnapshot) string {
	line := fmt.Sprintf("CPU      load %s (1 min), %s (5 min), %d%% of %d cores",
		formatDecimal(snapshot.CPU.Load1), formatDecimal(snapshot.CPU.Load5), snapshot.CPU.LoadPercent, snapshot.Cores)
	if snapshot.CPU.UsedPercent != nil {
		line += fmt.Sprintf(", %d%% used", *snapshot.CPU.UsedPercent)
	}
	return line
}

// stationMemoryLine shows the free RAM and the swap in use.
func stationMemoryLine(memory stationMemory) string {
	if memory.TotalMB <= 0 {
		return "RAM      not available"
	}
	line := fmt.Sprintf("RAM      %s of %s free (%d%%)",
		formatMegabytes(memory.AvailableMB), formatMegabytes(memory.TotalMB), memory.AvailablePercent)
	if memory.SwapTotalMB > 0 {
		line += fmt.Sprintf(", swap %s of %s used", formatMegabytes(memory.SwapUsedMB), formatMegabytes(memory.SwapTotalMB))
	}
	return line
}

// printStationRuns prints the runs that hold cores, oldest first.
func printStationRuns(output io.Writer, runs []stationRunEntry, home string) error {
	if len(runs) == 0 {
		_, err := fmt.Fprintln(output, "\nNo runs hold cores.")
		return err
	}
	fmt.Fprintln(output, "\nRUNS")
	table := tabwriter.NewWriter(output, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "LABEL\tFOLDER\tCORES\tAGE")
	for _, run := range runs {
		fmt.Fprintf(table, "%s\t%s\t%d\t%s\n", cleanCell(run.Label), stationFolder(run.Folder, home), run.Cores, formatSeconds(run.AgeSeconds))
	}
	return table.Flush()
}

// printStationQueue prints the runs that wait, in queue order.
func printStationQueue(output io.Writer, queue []stationQueueEntry, home string) error {
	if len(queue) == 0 {
		_, err := fmt.Fprintln(output, "\nNo runs wait.")
		return err
	}
	fmt.Fprintln(output, "\nQUEUE")
	table := tabwriter.NewWriter(output, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "LABEL\tFOLDER\tCORES\tWAITING\tREASON")
	for _, waiting := range queue {
		fmt.Fprintf(table, "%s\t%s\t%d\t%s\t%s\n", cleanCell(waiting.Label), stationFolder(waiting.Folder, home),
			waiting.Cores, formatSeconds(waiting.WaitingSeconds), cleanCell(waiting.Reason))
	}
	return table.Flush()
}

// printStationProcesses prints the busiest processes in the core's order.
func printStationProcesses(output io.Writer, processes []stationProcess) error {
	if len(processes) == 0 {
		_, err := fmt.Fprintln(output, "\nNo process list.")
		return err
	}
	fmt.Fprintln(output, "\nPROCESSES")
	table := tabwriter.NewWriter(output, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "PID\tCPU%\tMEMORY\tCOMMAND")
	for _, process := range processes {
		fmt.Fprintf(table, "%d\t%s\t%s\t%s\n", process.PID, formatDecimal(process.CPUPercent),
			formatMegabytes(process.MemoryMB), cleanCell(process.Command))
	}
	return table.Flush()
}

// stationFolder cleans a folder and shows the home directory as "~".
func stationFolder(folder, home string) string {
	cleaned := cleanCell(folder)
	return storeFolder(&cleaned, home)
}

// cleanCell makes text safe for one terminal cell: no control or format characters,
// and no tab or newline that would break the table.
func cleanCell(text string) string {
	return strings.NewReplacer("\n", " ", "\t", " ").Replace(printable(text))
}

// formatDecimal shows a number as the core rounded it, such as 9.8 or 12.
func formatDecimal(number float64) string {
	return strconv.FormatFloat(number, 'f', -1, 64)
}

// formatMegabytes shows a size in MB below 1 GB and in GB with one decimal above it.
func formatMegabytes(megabytes int64) string {
	if megabytes < 1024 {
		return fmt.Sprintf("%d MB", megabytes)
	}
	return fmt.Sprintf("%.1f GB", float64(megabytes)/1024)
}

// formatSeconds shows a duration as "41s", "5m 3s", or "2h 7m".
func formatSeconds(seconds int64) string {
	switch {
	case seconds < 60:
		return fmt.Sprintf("%ds", seconds)
	case seconds < 3600:
		return fmt.Sprintf("%dm %ds", seconds/60, seconds%60)
	default:
		return fmt.Sprintf("%dh %dm", seconds/3600, seconds%3600/60)
	}
}
