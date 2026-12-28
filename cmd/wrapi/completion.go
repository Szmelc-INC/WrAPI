package main

import (
	"fmt"
	"strings"

	"wrapi/internal/browser"
	"wrapi/internal/driver"
	"wrapi/internal/prompts"
)

// profileNameVerbs take an existing profile name as their next argument.
var profileNameVerbs = []string{"use", "copy", "rename", "rm", "export", "clean", "path"}

func completionCmd(x *cli) error {
	if err := x.parse(); err != nil {
		return err
	}
	script, err := completion(x.arg(0))
	if err != nil {
		return err
	}
	fmt.Print(script)
	return nil
}

// Verbs of `wrapi chain` that take the name of a chain, and of a run.
var (
	chainNameVerbs = []string{"show", "check", "run", "start"}
	chainRunVerbs  = []string{"log", "stop", "resume", "rm"}
)

// Verbs of `wrapi agent` that take a run.
var agentRunVerbs = []string{"log", "stop", "resume", "apply", "undo", "rm"}

// listChains, listRuns and listAgents list names like listProfiles.
const (
	listChains = `wrapi chain list --no-color 2>/dev/null | awk 'NR>1 { print $1 }'`
	listRuns   = `wrapi chain ps --no-color 2>/dev/null | awk 'NR>1 { print $1 }'`
	listAgents = `wrapi agent ps --no-color 2>/dev/null | awk 'NR>1 { print $1 }'`
)

// listHistory lists the ids of recent conversations in the history.
const listHistory = `wrapi history list --no-color -n 200 2>/dev/null | awk 'NR>1 { print $1 }'`

// listMemory lists the ids of notes for `wrapi memory show` and `rm`.
const listMemory = `wrapi memory ls --no-color 2>/dev/null | awk 'NR>1 { print $1 }'`

// listPrompts lists the names of prompts for `wrapi prompt show`.
const listPrompts = `wrapi prompt list --no-color 2>/dev/null | awk 'NR>1 { print $1 }'`

// listFunctions lists the names of functions for `wrapi fn show|test`.
const listFunctions = `wrapi fn list --no-color 2>/dev/null | awk 'NR>1 { print $1 }'`

// listWrappers lists the names of wrappers for `wrapi x` and `wrapi wrap
// show|run|rm`.
const listWrappers = `wrapi wrap list --no-color 2>/dev/null | awk 'NR>1 { print $1 }'`

// wrapNameVerbs take the name of a wrapper.
var wrapNameVerbs = []string{"show", "run", "rm", "path"}

// listProfiles lists profile names without depending on JSON tooling.
const listProfiles = `wrapi profile list --no-color 2>/dev/null | awk 'NR>1 { sub(/^[* ] +/, ""); print $1 }'`

// listDrivers lists what -driver takes: the sites, auto and the pool.
const listDrivers = `wrapi drivers --no-color 2>/dev/null | awk 'NR>1 { sub(/^[* ] +/, ""); print $1 }'`

// listRoutes lists the router/ROUTE drivers of a szmelc-router behind the
// server (none when it has no router).
const listRoutes = `wrapi drivers --routes 2>/dev/null`

// autoTags are the choices auto:TAG and the routing modes.
func autoTags() string {
	out := []string{driver.RouteEach, driver.RouteRace}
	for _, t := range driver.Tags {
		out = append(out, driver.AutoID+":"+t)
	}
	return strings.Join(out, " ")
}

func completion(shell string) (string, error) {
	var b strings.Builder
	// The soul pack is compiled in, so its names are a fixed list.
	packNames := strings.Join(prompts.PackNames(), " ")
	cmds := commands()
	var names []string
	for _, c := range cmds {
		names = append(names, c.name)
	}
	switch shell {
	case "bash":
		fmt.Fprintf(&b, "# bash completion for wrapi\n_wrapi() {\n  local cur=${COMP_WORDS[COMP_CWORD]}\n  local words=\"\"\n")
		fmt.Fprintf(&b, "  if [ \"$COMP_CWORD\" -eq 1 ]; then\n    words=\"%s help\"\n", strings.Join(names, " "))
		fmt.Fprintf(&b, "  elif [[ ${COMP_WORDS[COMP_CWORD-1]} == -driver || ${COMP_WORDS[COMP_CWORD-1]} == --driver ]]; then\n    words=\"$(%s) $(%s) %s\"\n", listDrivers, listRoutes, autoTags())
		fmt.Fprintf(&b, "  elif [ \"$COMP_CWORD\" -eq 3 ] && [ \"${COMP_WORDS[1]}\" = profile ]; then\n    case ${COMP_WORDS[2]} in\n      %s) words=$(%s) ;;\n", strings.Join(profileNameVerbs, "|"), listProfiles)
		fmt.Fprintf(&b, "    esac\n  elif [ \"$COMP_CWORD\" -eq 3 ] && [ \"${COMP_WORDS[1]}\" = chain ]; then\n    case ${COMP_WORDS[2]} in\n      %s) words=$(%s) ;;\n      %s) words=$(%s) ;;\n", strings.Join(chainNameVerbs, "|"), listChains, strings.Join(chainRunVerbs, "|"), listRuns)
		fmt.Fprintf(&b, "    esac\n  elif [ \"$COMP_CWORD\" -eq 3 ] && [ \"${COMP_WORDS[1]}\" = agent ]; then\n    case ${COMP_WORDS[2]} in\n      %s) words=$(%s) ;;\n", strings.Join(agentRunVerbs, "|"), listAgents)
		fmt.Fprintf(&b, "    esac\n  elif [ \"$COMP_CWORD\" -eq 3 ] && [ \"${COMP_WORDS[1]}\" = prompt ] && [ \"${COMP_WORDS[2]}\" = show ]; then\n    words=$(%s)\n", listPrompts)
		fmt.Fprintf(&b, "  elif [ \"$COMP_CWORD\" -eq 3 ] && [ \"${COMP_WORDS[1]}\" = prompt ] && [ \"${COMP_WORDS[2]}\" = install ]; then\n    words=\"%s\"\n", packNames)
		fmt.Fprintf(&b, "  elif [ \"$COMP_CWORD\" -eq 3 ] && [ \"${COMP_WORDS[1]}\" = memory ] && { [ \"${COMP_WORDS[2]}\" = show ] || [ \"${COMP_WORDS[2]}\" = rm ]; }; then\n    words=$(%s)\n", listMemory)
		fmt.Fprintf(&b, "  elif [ \"$COMP_CWORD\" -eq 3 ] && [ \"${COMP_WORDS[1]}\" = fn ]; then\n    case ${COMP_WORDS[2]} in\n      show|test) words=$(%s) ;;\n    esac\n", listFunctions)
		fmt.Fprintf(&b, "  elif [ \"$COMP_CWORD\" -eq 2 ] && [ \"${COMP_WORDS[1]}\" = x ]; then\n    words=$(%s)\n", listWrappers)
		fmt.Fprintf(&b, "  elif [ \"$COMP_CWORD\" -eq 3 ] && [ \"${COMP_WORDS[1]}\" = wrap ]; then\n    case ${COMP_WORDS[2]} in\n      %s) words=$(%s) ;;\n    esac\n", strings.Join(wrapNameVerbs, "|"), listWrappers)
		b.WriteString("  elif [ \"$COMP_CWORD\" -eq 3 ] && [ \"${COMP_WORDS[1]}\" = browser ]; then\n    case ${COMP_WORDS[2]} in\n")
		for _, a := range browser.Areas() {
			fmt.Fprintf(&b, "      %s) words=\"%s\" ;;\n", a, strings.Join(browserAreaVerbs(a), " "))
		}
		b.WriteString("    esac\n")
		fmt.Fprintf(&b, "  elif [ \"$COMP_CWORD\" -ge 3 ] && [ \"${COMP_WORDS[1]}\" = history ]; then\n    case ${COMP_WORDS[2]} in\n      %s) words=$(%s) ;;\n    esac\n", strings.Join(historyIDVerbs, "|"), listHistory)
		fmt.Fprintf(&b, "  elif [ \"$COMP_CWORD\" -eq 2 ]; then\n    case ${COMP_WORDS[1]} in\n      help) words=\"%s\" ;;\n", strings.Join(names, " "))
		for _, c := range cmds {
			if c.words != nil {
				fmt.Fprintf(&b, "      %s) words=\"%s\" ;;\n", c.name, strings.Join(c.words, " "))
			}
		}
		b.WriteString("    esac\n  fi\n  COMPREPLY=($(compgen -W \"$words\" -- \"$cur\"))\n}\ncomplete -o default -F _wrapi wrapi\n")
	case "zsh":
		b.WriteString("#compdef wrapi\n# zsh completion for wrapi\n_wrapi() {\n  local -a cmds\n  cmds=(\n")
		for _, c := range cmds {
			text := strings.ReplaceAll(c.summary, "`", "")
			fmt.Fprintf(&b, "    '%s:%s'\n", c.name, strings.ReplaceAll(text, "'", `'\''`))
		}
		b.WriteString("    'help:show help'\n  )\n  if (( CURRENT == 2 )); then\n    _describe command cmds\n    return\n  fi\n")
		fmt.Fprintf(&b, "  if [[ $words[CURRENT-1] == (-driver|--driver) ]]; then\n    compadd -- ${(f)\"$(%s)\"} ${(f)\"$(%s)\"} %s\n    return\n  fi\n", listDrivers, listRoutes, autoTags())
		fmt.Fprintf(&b, "  if (( CURRENT == 4 )) && [[ $words[2] == profile && $words[3] == (%s) ]]; then\n    compadd -- ${(f)\"$(%s)\"}\n    return\n  fi\n", strings.Join(profileNameVerbs, "|"), listProfiles)
		for _, v := range []struct {
			verbs []string
			list  string
		}{{chainNameVerbs, listChains}, {chainRunVerbs, listRuns}} {
			fmt.Fprintf(&b, "  if (( CURRENT == 4 )) && [[ $words[2] == chain && $words[3] == (%s) ]]; then\n    compadd -- ${(f)\"$(%s)\"}\n    return\n  fi\n", strings.Join(v.verbs, "|"), v.list)
		}
		fmt.Fprintf(&b, "  if (( CURRENT == 4 )) && [[ $words[2] == agent && $words[3] == (%s) ]]; then\n    compadd -- ${(f)\"$(%s)\"}\n    return\n  fi\n", strings.Join(agentRunVerbs, "|"), listAgents)
		fmt.Fprintf(&b, "  if (( CURRENT == 4 )) && [[ $words[2] == prompt && $words[3] == show ]]; then\n    compadd -- ${(f)\"$(%s)\"}\n    return\n  fi\n", listPrompts)
		fmt.Fprintf(&b, "  if (( CURRENT == 4 )) && [[ $words[2] == prompt && $words[3] == install ]]; then\n    compadd -- %s\n    return\n  fi\n", packNames)
		fmt.Fprintf(&b, "  if (( CURRENT == 4 )) && [[ $words[2] == memory && $words[3] == (show|rm) ]]; then\n    compadd -- ${(f)\"$(%s)\"}\n    return\n  fi\n", listMemory)
		fmt.Fprintf(&b, "  if (( CURRENT == 4 )) && [[ $words[2] == fn && $words[3] == (show|test) ]]; then\n    compadd -- ${(f)\"$(%s)\"}\n    return\n  fi\n", listFunctions)
		fmt.Fprintf(&b, "  if (( CURRENT == 3 )) && [[ $words[2] == x ]] || (( CURRENT == 4 )) && [[ $words[2] == wrap && $words[3] == (%s) ]]; then\n    compadd -- ${(f)\"$(%s)\"}\n    return\n  fi\n", strings.Join(wrapNameVerbs, "|"), listWrappers)
		b.WriteString("  if (( CURRENT == 4 )) && [[ $words[2] == browser ]]; then\n    case $words[3] in\n")
		for _, a := range browser.Areas() {
			fmt.Fprintf(&b, "      %s) compadd %s; return ;;\n", a, strings.Join(browserAreaVerbs(a), " "))
		}
		b.WriteString("    esac\n  fi\n")
		fmt.Fprintf(&b, "  if (( CURRENT >= 4 )) && [[ $words[2] == history && $words[3] == (%s) ]]; then\n    compadd -- ${(f)\"$(%s)\"}\n    return\n  fi\n", strings.Join(historyIDVerbs, "|"), listHistory)
		b.WriteString("  if (( CURRENT == 3 )); then\n    case $words[2] in\n")
		fmt.Fprintf(&b, "      help) compadd %s; return ;;\n", strings.Join(names, " "))
		for _, c := range cmds {
			if c.words != nil {
				fmt.Fprintf(&b, "      %s) compadd %s; return ;;\n", c.name, strings.Join(c.words, " "))
			}
		}
		b.WriteString("    esac\n  fi\n  _files\n}\nif [[ $funcstack[1] == _wrapi ]]; then\n  _wrapi \"$@\"\nelse\n  compdef _wrapi wrapi\nfi\n")
	case "fish":
		b.WriteString("# fish completion for wrapi\n")
		for _, c := range cmds {
			text := strings.ReplaceAll(strings.ReplaceAll(c.summary, "`", ""), "'", `\'`)
			fmt.Fprintf(&b, "complete -c wrapi -n __fish_use_subcommand -f -a %s -d '%s'\n", c.name, text)
			if c.words != nil {
				fmt.Fprintf(&b, "complete -c wrapi -n '__fish_seen_subcommand_from %s; and test (count (commandline -opc)) -eq 2' -f -a '%s'\n", c.name, strings.Join(c.words, " "))
			}
		}
		fmt.Fprintf(&b, "function __wrapi_drivers\n  %s\n  %s\n  string split ' ' '%s'\nend\n", listDrivers, listRoutes, autoTags())
		b.WriteString("complete -c wrapi -n 'contains -- (commandline -opc)[-1] -driver --driver' -f -a '(__wrapi_drivers)'\n")
		fmt.Fprintf(&b, "function __wrapi_profiles\n  %s\nend\n", listProfiles)
		fmt.Fprintf(&b, "complete -c wrapi -n '__fish_seen_subcommand_from profile; and test (count (commandline -opc)) -eq 3; and __fish_seen_subcommand_from %s' -f -a '(__wrapi_profiles)'\n", strings.Join(profileNameVerbs, " "))
		fmt.Fprintf(&b, "function __wrapi_prompts\n  %s\nend\n", listPrompts)
		b.WriteString("complete -c wrapi -n '__fish_seen_subcommand_from prompt; and test (count (commandline -opc)) -eq 3; and __fish_seen_subcommand_from show' -f -a '(__wrapi_prompts)'\n")
		fmt.Fprintf(&b, "complete -c wrapi -n '__fish_seen_subcommand_from prompt; and test (count (commandline -opc)) -eq 3; and __fish_seen_subcommand_from install' -f -a '%s'\n", packNames)
		fmt.Fprintf(&b, "function __wrapi_memory\n  %s\nend\n", listMemory)
		b.WriteString("complete -c wrapi -n '__fish_seen_subcommand_from memory; and test (count (commandline -opc)) -eq 3; and __fish_seen_subcommand_from show rm' -f -a '(__wrapi_memory)'\n")
		fmt.Fprintf(&b, "function __wrapi_wrappers\n  %s\nend\n", listWrappers)
		b.WriteString("complete -c wrapi -n '__fish_seen_subcommand_from x; and test (count (commandline -opc)) -eq 2' -f -a '(__wrapi_wrappers)'\n")
		fmt.Fprintf(&b, "complete -c wrapi -n '__fish_seen_subcommand_from wrap; and __fish_seen_subcommand_from %s; and test (count (commandline -opc)) -eq 3' -f -a '(__wrapi_wrappers)'\n", strings.Join(wrapNameVerbs, " "))
		for _, a := range browser.Areas() {
			fmt.Fprintf(&b, "complete -c wrapi -n '__fish_seen_subcommand_from browser; and __fish_seen_subcommand_from %s; and test (count (commandline -opc)) -eq 3' -f -a '%s'\n", a, strings.Join(browserAreaVerbs(a), " "))
		}
		fmt.Fprintf(&b, "function __wrapi_functions\n  %s\nend\n", listFunctions)
		b.WriteString("complete -c wrapi -n '__fish_seen_subcommand_from fn; and test (count (commandline -opc)) -eq 3; and __fish_seen_subcommand_from show test' -f -a '(__wrapi_functions)'\n")
		fmt.Fprintf(&b, "function __wrapi_history\n  %s\nend\n", listHistory)
		fmt.Fprintf(&b, "complete -c wrapi -n '__fish_seen_subcommand_from history; and test (count (commandline -opc)) -ge 3; and __fish_seen_subcommand_from %s' -f -a '(__wrapi_history)'\n", strings.Join(historyIDVerbs, " "))
		fmt.Fprintf(&b, "function __wrapi_chains\n  %s\nend\nfunction __wrapi_runs\n  %s\nend\n", listChains, listRuns)
		for _, v := range []struct {
			verbs []string
			list  string
		}{{chainNameVerbs, "__wrapi_chains"}, {chainRunVerbs, "__wrapi_runs"}} {
			fmt.Fprintf(&b, "complete -c wrapi -n '__fish_seen_subcommand_from chain; and test (count (commandline -opc)) -eq 3; and __fish_seen_subcommand_from %s' -f -a '(%s)'\n", strings.Join(v.verbs, " "), v.list)
		}
		fmt.Fprintf(&b, "function __wrapi_agents\n  %s\nend\n", listAgents)
		fmt.Fprintf(&b, "complete -c wrapi -n '__fish_seen_subcommand_from agent; and test (count (commandline -opc)) -eq 3; and __fish_seen_subcommand_from %s' -f -a '(__wrapi_agents)'\n", strings.Join(agentRunVerbs, " "))
	default:
		return "", usageError("usage: wrapi completion bash|zsh|fish")
	}
	return b.String(), nil
}
