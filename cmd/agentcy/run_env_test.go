package main

import (
	"reflect"
	"testing"
)

func TestCapEnvironment(t *testing.T) {
	const absent = "<absent>"
	tests := []struct {
		name     string
		input    []string
		variable string
		want     string
	}{
		{"cores variable is always set", []string{"AGENTCY_CORES=99"}, "AGENTCY_CORES", "4"},
		{"absent variable is set", nil, "GOMAXPROCS", "4"},
		{"lower value stays", []string{"GOMAXPROCS=2"}, "GOMAXPROCS", "2"},
		{"equal value stays", []string{"CARGO_BUILD_JOBS=4"}, "CARGO_BUILD_JOBS", "4"},
		{"higher value is capped", []string{"CMAKE_BUILD_PARALLEL_LEVEL=16"}, "CMAKE_BUILD_PARALLEL_LEVEL", "4"},
		{"text value is replaced", []string{"CTEST_PARALLEL_LEVEL=abc"}, "CTEST_PARALLEL_LEVEL", "4"},
		{"zero is replaced", []string{"PYTEST_XDIST_AUTO_NUM_WORKERS=0"}, "PYTEST_XDIST_AUTO_NUM_WORKERS", "4"},
		{"negative is replaced", []string{"OMP_NUM_THREADS=-3"}, "OMP_NUM_THREADS", "4"},
		{"empty is replaced", []string{"RAYON_NUM_THREADS="}, "RAYON_NUM_THREADS", "4"},

		{"goflags absent gets -p", nil, "GOFLAGS", "-p=4"},
		{"goflags empty gets -p", []string{"GOFLAGS="}, "GOFLAGS", "-p=4"},
		{"goflags without -p appends it", []string{"GOFLAGS=-mod=vendor -race"}, "GOFLAGS", "-mod=vendor -race -p=4"},
		{"goflags higher -p is lowered in place", []string{"GOFLAGS=-mod=vendor -p=16 -race"}, "GOFLAGS", "-mod=vendor -p=4 -race"},
		{"goflags lower -p stays", []string{"GOFLAGS=-p=2 -race"}, "GOFLAGS", "-p=2 -race"},
		{"goflags space form is ignored", []string{"GOFLAGS=-p 16"}, "GOFLAGS", "-p 16 -p=4"},

		{"makeflags absent is not added", []string{"PATH=/bin"}, "MAKEFLAGS", absent},
		{"makeflags serial is not changed", []string{"MAKEFLAGS=-k -s"}, "MAKEFLAGS", "-k -s"},
		{"makeflags -jK above cap is lowered", []string{"MAKEFLAGS=-k -j16"}, "MAKEFLAGS", "-k -j4"},
		{"makeflags -jK below cap stays", []string{"MAKEFLAGS=-j2"}, "MAKEFLAGS", "-j2"},
		{"makeflags -j K is lowered", []string{"MAKEFLAGS=-j 16 -k"}, "MAKEFLAGS", "-j4 -k"},
		{"makeflags -j K below cap stays", []string{"MAKEFLAGS=-j 2 -k"}, "MAKEFLAGS", "-j2 -k"},
		{"makeflags bare -j becomes -jN", []string{"MAKEFLAGS=-j"}, "MAKEFLAGS", "-j4"},
		{"makeflags bare -j before a flag", []string{"MAKEFLAGS=-j -k"}, "MAKEFLAGS", "-j4 -k"},
		{"makeflags --jobs=K is lowered", []string{"MAKEFLAGS=--jobs=16"}, "MAKEFLAGS", "-j4"},
		{"makeflags --jobs K is lowered", []string{"MAKEFLAGS=--jobs 16"}, "MAKEFLAGS", "-j4"},
		{"makeflags bare --jobs becomes -jN", []string{"MAKEFLAGS=--jobs"}, "MAKEFLAGS", "-j4"},
		{"makeflags with jobserver", []string{"MAKEFLAGS= -j16 --jobserver-auth=3,4"}, "MAKEFLAGS", "-j4 --jobserver-auth=3,4"},
		{"makeflags first-word bundle is unchanged", []string{"MAKEFLAGS=kj16 --jobserver-auth=3,4"}, "MAKEFLAGS", "kj16 --jobserver-auth=3,4"},
		{"goflags repeated -p= all capped", []string{"GOFLAGS=-p=2 -p=16"}, "GOFLAGS", "-p=2 -p=4"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			before := append([]string(nil), test.input...)

			got := capEnvironment(test.input, 4)

			value, found := lookupEntry(got, test.variable)
			if !found {
				value = absent
			}
			if value != test.want {
				t.Fatalf("%s = %q, want %q", test.variable, value, test.want)
			}
			if !reflect.DeepEqual(test.input, before) {
				t.Fatalf("input changed: %q, was %q", test.input, before)
			}
		})
	}
}

func TestCapEnvironmentKeepsOrderAndAppendsNewEntriesLast(t *testing.T) {
	input := []string{"B=2", "GOMAXPROCS=16", "A=1"}
	got := capEnvironment(input, 4)

	wantPrefix := []string{"B=2", "GOMAXPROCS=4", "A=1", "AGENTCY_CORES=4"}
	if !reflect.DeepEqual(got[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("got %q, want prefix %q", got, wantPrefix)
	}
}

func TestSubstituteCores(t *testing.T) {
	tests := []struct {
		name  string
		input []string
		want  []string
	}{
		{name: "nil", input: nil, want: []string{}},
		{name: "no placeholder", input: []string{"jest", "--ci"}, want: []string{"jest", "--ci"}},
		{name: "one placeholder", input: []string{"jest", "--maxWorkers={cores}"}, want: []string{"jest", "--maxWorkers=6"}},
		{name: "several in one argument", input: []string{"{cores}/{cores}"}, want: []string{"6/6"}},
		{name: "other braces stay", input: []string{"{core}", "{CORES}", "{}"}, want: []string{"{core}", "{CORES}", "{}"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			before := append([]string(nil), test.input...)
			got := substituteCores(test.input, 6)

			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %q, want %q", got, test.want)
			}
			if !reflect.DeepEqual(test.input, before) {
				t.Fatalf("input changed: %q, was %q", test.input, before)
			}
		})
	}
}
