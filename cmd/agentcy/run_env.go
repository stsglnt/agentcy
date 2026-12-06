package main

import (
	"strconv"
	"strings"
)

// coresVariable tells a child process how many cores its run was granted.
const coresVariable = "AGENTCY_CORES"

// cappedVariables are the environment variables that hold one parallelism number.
var cappedVariables = []string{
	"GOMAXPROCS",
	"CARGO_BUILD_JOBS",
	"CMAKE_BUILD_PARALLEL_LEVEL",
	"CTEST_PARALLEL_LEVEL",
	"PYTEST_XDIST_AUTO_NUM_WORKERS",
	"OMP_NUM_THREADS",
	"RAYON_NUM_THREADS",
}

// capEnvironment returns a copy of environment ("KEY=value" entries, as os.Environ gives)
// with the parallelism variables capped to cores. A value that is already a positive
// integer at or below cores stays. Existing entries keep their order and new entries
// go at the end. The input slice is not changed.
func capEnvironment(environment []string, cores int) []string {
	result := append([]string(nil), environment...)
	number := strconv.Itoa(cores)

	result = setEntry(result, coresVariable, number)
	for _, name := range cappedVariables {
		current, _ := lookupEntry(result, name)
		result = setEntry(result, name, capNumber(current, cores))
	}

	currentGoFlags, _ := lookupEntry(result, "GOFLAGS")
	result = setEntry(result, "GOFLAGS", capGoFlags(currentGoFlags, cores))

	// MAKEFLAGS is only lowered. A serial make must stay serial.
	if currentMakeFlags, found := lookupEntry(result, "MAKEFLAGS"); found {
		result = setEntry(result, "MAKEFLAGS", capMakeFlags(currentMakeFlags, cores))
	}
	return result
}

// substituteCores returns a copy of arguments with every literal "{cores}" replaced by the number.
func substituteCores(arguments []string, cores int) []string {
	number := strconv.Itoa(cores)
	result := make([]string, len(arguments))
	for index, argument := range arguments {
		result[index] = strings.ReplaceAll(argument, "{cores}", number)
	}
	return result
}

// lookupEntry returns the value of the last entry named name and whether it exists.
func lookupEntry(environment []string, name string) (string, bool) {
	index := entryIndex(environment, name)
	if index < 0 {
		return "", false
	}
	return strings.TrimPrefix(environment[index], name+"="), true
}

// setEntry replaces the last entry named name, or appends one when none exists.
// It changes and returns its argument, so callers pass their own copy.
func setEntry(environment []string, name, value string) []string {
	index := entryIndex(environment, name)
	if index < 0 {
		return append(environment, name+"="+value)
	}
	environment[index] = name + "=" + value
	return environment
}

// entryIndex returns the index of the last entry named name, or -1.
func entryIndex(environment []string, name string) int {
	for index := len(environment) - 1; index >= 0; index-- {
		if strings.HasPrefix(environment[index], name+"=") {
			return index
		}
	}
	return -1
}

// parsePositive returns the number in text when it is a positive integer.
func parsePositive(text string) (int, bool) {
	number, err := strconv.Atoi(text)
	if err != nil || number <= 0 {
		return 0, false
	}
	return number, true
}

// capNumber returns value when it is a positive integer at or below cores, else cores.
func capNumber(value string, cores int) string {
	if number, ok := parsePositive(value); ok && number <= cores {
		return value
	}
	return strconv.Itoa(cores)
}

// capGoFlags lowers every existing "-p=K" flag above cores, or appends "-p=cores"
// when the value has none. All other flags keep their order.
func capGoFlags(value string, cores int) string {
	flags := strings.Fields(value)
	found := false
	for index, flag := range flags {
		if limit, isParallel := strings.CutPrefix(flag, "-p="); isParallel {
			flags[index] = "-p=" + capNumber(limit, cores)
			found = true
		}
	}
	if !found {
		flags = append(flags, "-p="+strconv.Itoa(cores))
	}
	return strings.Join(flags, " ")
}

// capMakeFlags lowers a jobs flag above cores, or a bare one, to "-jN". It
// recognizes -jK, -j K, bare -j, --jobs=K, --jobs K and bare --jobs. It adds
// nothing when no jobs flag is present.
//
// Not handled: the short-flag bundle that GNU make writes as the first word of an
// exported MAKEFLAGS (for example "kj8"). Rewriting inside a bundle is easy to get
// wrong, so a value whose first word is such a bundle is returned unchanged.
func capMakeFlags(value string, cores int) string {
	words := strings.Fields(value)
	if len(words) == 0 || isFlagBundle(words[0]) {
		return value
	}
	result := make([]string, 0, len(words))
	for index := 0; index < len(words); index++ {
		limit, isJobs, takesNext := splitJobsWord(words, index)
		if !isJobs {
			result = append(result, words[index])
			continue
		}
		if takesNext {
			index++
		}
		result = append(result, "-j"+capNumber(limit, cores))
	}
	return strings.Join(result, " ")
}

// isFlagBundle reports whether word is a GNU make short-flag bundle that contains j.
func isFlagBundle(word string) bool {
	return !strings.HasPrefix(word, "-") && strings.Contains(word, "j")
}

// splitJobsWord reads the jobs flag at words[index]. It returns the limit text
// ("" when bare), whether the word is a jobs flag, and whether the next word is
// the limit.
func splitJobsWord(words []string, index int) (limit string, isJobs bool, takesNext bool) {
	word := words[index]
	if rest, ok := strings.CutPrefix(word, "--jobs="); ok {
		return rest, true, false
	}
	if word == "-j" || word == "--jobs" {
		if index+1 < len(words) {
			if _, ok := parsePositive(words[index+1]); ok {
				return words[index+1], true, true
			}
		}
		return "", true, false
	}
	if rest, ok := strings.CutPrefix(word, "-j"); ok {
		if _, valid := parsePositive(rest); valid {
			return rest, true, false
		}
	}
	return "", false, false
}
