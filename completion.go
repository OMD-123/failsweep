package main

import (
	"flag"
	"fmt"
	"io"
	"strings"
)

// Only fixed command names and registered flags enter these scripts.
func completion(args []string, out io.Writer, f *flag.FlagSet) (int, error) {
	if len(args) != 1 {
		return 0, fmt.Errorf("usage: failsweep completion bash|zsh|fish")
	}
	const commands = "init run replay accept show version help completion"
	const help = "-h -help --help"
	flags := func(set *flag.FlagSet) string {
		words := help
		set.VisitAll(func(option *flag.Flag) {
			words += " -" + option.Name + " --" + option.Name
		})
		return words
	}
	sweep := flags(f)
	flagSet := func(register func(*flag.FlagSet)) string {
		set := newFlags("failsweep", io.Discard)
		register(set)
		return flags(set)
	}
	acceptFlags := flagSet(func(set *flag.FlagSet) { addAcceptFlags(set) })
	showFlags := flagSet(func(set *flag.FlagSet) { addShowFlags(set) })
	replayFlags := flagSet(func(set *flag.FlagSet) {
		var o options
		addReplayFlags(set, &o)
	})
	type group struct{ verb, words string }
	groups := []group{
		{"accept", acceptFlags},
		{"show", showFlags},
		{"replay", replayFlags},
		{"init", help},
		{"completion", "bash zsh fish"},
	}
	root := commands + " -version --version " + sweep
	switch args[0] {
	case "bash", "zsh":
		bash := args[0] == "bash"
		fmt.Fprintln(out, "_failsweep() {")
		fmt.Fprintln(out, "  local first choices")
		if bash {
			fmt.Fprintln(out, "  local i")
			fmt.Fprintln(out, "  for ((i=1; i<COMP_CWORD; i++)); do [[ ${COMP_WORDS[i]} == -- ]] && return; done")
			fmt.Fprintln(out, "  if (( COMP_CWORD > 1 )) && [[ ${COMP_WORDS[COMP_CWORD-1]} == --config || ${COMP_WORDS[COMP_CWORD-1]} == -config ]]; then")
			fmt.Fprintln(out, `    mapfile -t COMPREPLY < <(compgen -f -- "${COMP_WORDS[COMP_CWORD]}")`)
			fmt.Fprintln(out, "    return")
			fmt.Fprintln(out, "  fi")
			fmt.Fprintln(out, "  if (( COMP_CWORD == 1 )); then first=root; else first=${COMP_WORDS[1]}; fi")
		} else {
			fmt.Fprintln(out, "  local i")
			fmt.Fprintln(out, "  for ((i=2; i<CURRENT; i++)); do [[ ${words[i]} == -- ]] && return; done")
			fmt.Fprintln(out, "  if (( CURRENT > 2 )) && [[ ${words[CURRENT-1]} == --config || ${words[CURRENT-1]} == -config ]]; then _files; return; fi")
			fmt.Fprintln(out, "  if (( CURRENT == 2 )); then first=root; else first=${words[2]}; fi")
		}
		fmt.Fprintln(out, "  case \"$first\" in")
		fmt.Fprintf(out, "    root) choices='%s' ;;\n", root)
		fmt.Fprintf(out, "    run|-*) choices='%s' ;;\n", sweep)
		for _, g := range groups {
			fmt.Fprintf(out, "    %s) choices='%s' ;;\n", g.verb, g.words)
		}
		fmt.Fprintln(out, "    *) return 1 ;;")
		fmt.Fprintln(out, "  esac")
		if bash {
			fmt.Fprintln(out, `  COMPREPLY=( $(compgen -W "$choices" -- "${COMP_WORDS[COMP_CWORD]}") )`)
			fmt.Fprintln(out, "}\ncomplete -F _failsweep failsweep")
		} else {
			fmt.Fprintln(out, "  compadd -- ${=choices}")
			fmt.Fprintln(out, "}\ncompdef _failsweep failsweep")
		}
	case "fish":
		fmt.Fprintln(out, "complete -c failsweep -f")
		fmt.Fprintln(out, "function __failsweep_words")
		fmt.Fprintln(out, "  commandline --current-process --tokens-expanded --cut-at-cursor")
		fmt.Fprintln(out, "end")
		fmt.Fprintln(out, "function __failsweep_has_separator")
		fmt.Fprintln(out, "  contains -- -- (__failsweep_words)")
		fmt.Fprintln(out, "end")
		fmt.Fprintln(out, "function __failsweep_sweep_position")
		fmt.Fprintln(out, "  set -l words (__failsweep_words)")
		fmt.Fprintln(out, "  __failsweep_has_separator; and return 1")
		fmt.Fprintln(out, "  test (count $words) -eq 1; or test \"$words[2]\" = run; or string match -q -- \"-*\" \"$words[2]\"")
		fmt.Fprintln(out, "end")
		fmt.Fprintln(out, "function __failsweep_command_is")
		fmt.Fprintln(out, "  set -l words (__failsweep_words)")
		fmt.Fprintln(out, "  not __failsweep_has_separator; and test (count $words) -ge 2; and test \"$words[2]\" = $argv[1]")
		fmt.Fprintln(out, "end")
		fmt.Fprintf(out, "complete -c failsweep -n 'not __failsweep_has_separator; and test (count (__failsweep_words)) -eq 1' -a '%s'\n", commands)
		emit := func(condition, words string) {
			for _, word := range strings.Fields(words) {
				if word == "-h" {
					fmt.Fprintf(out, "complete -c failsweep -n '%s' -s h\n", condition)
				} else if name, ok := strings.CutPrefix(word, "--"); ok {
					args := ""
					if name == "config" {
						args = " -r -F"
					}
					fmt.Fprintf(out, "complete -c failsweep -n '%s' -o %s -l %s%s\n", condition, name, name, args)
				}
			}
		}
		emit("__failsweep_sweep_position", "--version")
		emit("__failsweep_sweep_position", sweep)
		for _, g := range groups {
			condition := "__failsweep_command_is " + g.verb
			if g.verb == "completion" {
				fmt.Fprintf(out, "complete -c failsweep -n '%s' -a '%s'\n", condition, g.words)
			} else {
				emit(condition, g.words)
			}
		}
	default:
		return 0, fmt.Errorf("unknown shell %q: choose bash, zsh or fish", args[0])
	}
	return exitClean, nil
}
