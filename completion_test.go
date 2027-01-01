package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestCompletion(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("failsweep.json", []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("completion-config.json", nil, 0600); err != nil {
		t.Fatal(err)
	}
	var help bytes.Buffer
	run([]string{"--help"}, io.Discard, &help)
	flags := regexp.MustCompile(`(?m)^  -([a-z-]+)`).FindAllStringSubmatch(help.String(), -1)
	if len(flags) == 0 {
		t.Fatal("no flags in help")
	}
	for _, shell := range []string{"bash", "zsh", "fish"} {
		var out bytes.Buffer
		if run([]string{"completion", shell}, &out, io.Discard) != exitClean {
			t.Fatal(shell)
		}
		if shell == "fish" {
			for _, line := range strings.Split(out.String(), "\n") {
				if strings.Contains(line, "-l reason") && !strings.Contains(line, "__failsweep_command_is accept") {
					t.Error(line)
				}
				if strings.Contains(line, "-l version") && !strings.Contains(line, "__failsweep_sweep_position") {
					t.Error(line)
				}
			}
			if !strings.Contains(out.String(), "-o reason -l reason") || !strings.Contains(out.String(), "-o version -l version") {
				t.Error("missing scoped Fish flags")
			}
			if strings.Contains(out.String(), "commandline -o") || !strings.Contains(out.String(), "--tokens-expanded") || !strings.Contains(out.String(), "__failsweep_has_separator") {
				t.Error("Fish completion does not use current token and separator helpers")
			}
			if !strings.Contains(out.String(), "-o config -l config -r -F") {
				t.Error("Fish config option does not complete filenames")
			}
		} else {
			checkShellChoices(t, shell, out.String())
			checkShellSeparatorAndConfig(t, shell, out.String())
		}
		script := " " + strings.Join(strings.Fields(strings.ReplaceAll(out.String(), "'", " ")), " ") + " "
		check := func(word string) {
			t.Helper()
			if !strings.Contains(script, " "+word+" ") {
				t.Errorf("%s missing %s", shell, word)
			}
		}
		short, long := "-", "--"
		if shell == "fish" {
			short, long = "-o ", "-l "
			check("-s h")
		} else {
			check("-h")
		}
		names := []string{"help"}
		for _, flag := range flags {
			names = append(names, flag[1])
		}
		for _, name := range names {
			check(short + name)
			check(long + name)
		}
		for _, cmd := range []string{"init", "run", "replay", "accept", "show", "version", "help", "completion"} {
			check(cmd)
		}
	}
	for _, args := range [][]string{{"completion"}, {"completion", "unknown"}, {"completion", "bash", "fish"}} {
		if run(args, io.Discard, io.Discard) != exitTrouble {
			t.Errorf("accepted %v", args)
		}
	}
}

func checkShellSeparatorAndConfig(t *testing.T, shell, script string) {
	t.Helper()
	path, err := exec.LookPath(shell)
	if err != nil {
		t.Logf("%s unavailable", shell)
		return
	}
	var input string
	if shell == "bash" {
		input = script + `
COMP_WORDS=(failsweep run -- "")
COMP_CWORD=3
_failsweep
printf 'separator:%s\n' "${COMPREPLY[@]}"
COMP_WORDS=(failsweep run --config completion)
COMP_CWORD=3
_failsweep
printf 'config:%s\n' "${COMPREPLY[@]}"
`
	} else {
		input = "compdef() { :; }\ncompadd() { shift; printf '%s\\n' \"$@\"; }\n_files() { print -r -- completion-config.json; }\n" + script + `
words=(failsweep run -- "")
CURRENT=4
_failsweep
print 'separator:'
words=(failsweep run --config completion)
CURRENT=4
_failsweep
print 'config:'
`
	}
	cmd := exec.Command(path, "-c", input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v: %s", shell, err, out)
	}
	text := string(out)
	if strings.Contains(text, "--budget") {
		t.Errorf("%s offered flags after --: %s", shell, text)
	}
	if !strings.Contains(text, "completion-config.json") {
		t.Errorf("%s did not complete config filenames: %s", shell, text)
	}
}

func checkShellChoices(t *testing.T, shell, script string) {
	t.Helper()
	path, err := exec.LookPath(shell)
	if err != nil {
		t.Logf("%s unavailable", shell)
		return
	}
	for _, tc := range []struct{ verb, want, reject string }{
		{"", "--version", "--reason"},
		{"accept", "--reason", "--version"},
		{"run", "--budget", "--reason --version"},
		{"show", "--no-color", "--reason --version --budget"},
		{"replay", "--db", "--reason --version --budget"},
		{"completion", "bash", "--version --reason"},
	} {
		input := script + `
COMP_WORDS=(failsweep $1 "")
COMP_CWORD=$((${#COMP_WORDS[@]} - 1))
_failsweep
printf '%s\n' "${COMPREPLY[@]}"
`
		if shell == "zsh" {
			input = "compdef() { :; }\ncompadd() { shift; printf '%s\\n' \"$@\"; }\n" + script + `
words=(failsweep $1 "")
CURRENT=${#words[@]}
_failsweep
`
		}
		cmd := exec.Command(path, "-c", input, shell, tc.verb)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", shell, err, out)
		}
		choices := " " + strings.Join(strings.Fields(string(out)), " ") + " "
		if !strings.Contains(choices, " "+tc.want+" ") {
			t.Errorf("%s %s missing %s in %s", shell, tc.verb, tc.want, choices)
		}
		for _, bad := range strings.Fields(tc.reject) {
			if strings.Contains(choices, " "+bad+" ") {
				t.Errorf("%s %s offered %s", shell, tc.verb, bad)
			}
		}
	}
}
