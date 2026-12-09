package main

import (
	"fmt"
	"io"
)

// Completion scripts ask "redial __complete" for host names, so they follow
// the sessions file and ~/.ssh/config as they change.

const bashCompletion = `# bash completion for redial
# Host names are matched and inserted as literal text, never expanded. The
# word being completed is read from COMP_LINE, so a ':' in a name (which
# bash treats as a word break) or a quote typed so far does not confuse it.
_redial_add() {
	local w q
	for w in "$@"; do
		if [[ $w == "$_redial_dq"* ]]; then
			printf -v q '%q' "$w"
			# Readline replaces only the text after the last word break.
			if [ -n "$_redial_brk" ] && [[ $q == "$_redial_brk"* ]]; then
				q=${q#"$_redial_brk"}
			fi
			COMPREPLY+=("$q")
		fi
	done
}
_redial_hosts() {
	local line
	hosts=()
	while IFS= read -r line; do
		hosts+=("$line")
	done < <(redial __complete 2>/dev/null)
}
_redial() {
	local line=${COMP_LINE:0:COMP_POINT} cur sub="" n
	local -a parts hosts
	read -r -a parts <<< "$line"
	n=${#parts[@]}
	if [ -z "$line" ] || [[ $line == *[[:space:]] ]]; then
		cur=""
		n=$((n + 1))
	else
		cur=${parts[n-1]}
	fi
	[ "${#parts[@]}" -ge 2 ] && sub=${parts[1]}
	# What was typed, without the quoting: backslashes and an opening quote.
	_redial_dq=${cur//\\/}
	_redial_dq=${_redial_dq#[\"\']}
	# The part before the last ':' (when ':' breaks words), which readline
	# keeps on the line.
	_redial_brk=""
	if [[ $cur == *:* ]] && [[ $COMP_WORDBREAKS == *:* ]]; then
		_redial_brk=${cur%"${cur##*:}"}
	fi
	COMPREPLY=()
	if [ "$n" -le 2 ]; then
		_redial_hosts
		_redial_add list add rm import sync agent completion version "${hosts[@]}"
	elif [ "$sub" = rm ]; then
		_redial_hosts
		_redial_add "${hosts[@]}"
	elif [ "$sub" = completion ]; then
		_redial_add bash zsh fish
	elif [ "$sub" = agent ]; then
		_redial_add install uninstall status
	elif [ "$sub" = import ] && [ "$n" -eq 3 ]; then
		_redial_add ssh-config known-hosts
	elif [ "$sub" = import ]; then
		_redial_add --apply --into --host --json --rename --include-duplicates --allow-commands --no-ssh-config
	fi
}
complete -F _redial redial
`

const zshCompletion = `#compdef redial
# zsh completion for redial
_redial() {
	local -a hosts
	hosts=(${(f)"$(redial __complete 2>/dev/null)"})
	if (( CURRENT == 2 )); then
		_alternative 'commands:command:(list add rm import sync agent completion version)' 'hosts:host:compadd -a hosts'
	elif [[ $words[2] == rm ]]; then
		compadd -a hosts
	elif [[ $words[2] == completion ]]; then
		compadd bash zsh fish
	elif [[ $words[2] == agent ]]; then
		compadd install uninstall status
	elif [[ $words[2] == import ]] && (( CURRENT == 3 )); then
		compadd ssh-config known-hosts
	elif [[ $words[2] == import ]]; then
		compadd -- --apply --into --host --json --rename --include-duplicates --allow-commands --no-ssh-config
		_files
	fi
}
if [[ $zsh_eval_context[-1] == loadautofunc ]]; then
	_redial "$@"
else
	compdef _redial redial
fi
`

const fishCompletion = `# fish completion for redial
complete -c redial -f
complete -c redial -n __fish_use_subcommand -a 'list add rm import sync agent completion version'
complete -c redial -n __fish_use_subcommand -a '(redial __complete 2>/dev/null)'
complete -c redial -n '__fish_seen_subcommand_from rm' -a '(redial __complete 2>/dev/null)'
complete -c redial -n '__fish_seen_subcommand_from completion' -a 'bash zsh fish'
complete -c redial -n '__fish_seen_subcommand_from agent' -a 'install uninstall status'
complete -c redial -n '__fish_seen_subcommand_from import; and not __fish_seen_subcommand_from ssh-config known-hosts' -a 'ssh-config known-hosts'
complete -c redial -n '__fish_seen_subcommand_from ssh-config known-hosts' -F -a '--apply --into --host --json --rename --include-duplicates --allow-commands --no-ssh-config'
`

func (a *app) completion(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("completion: usage: redial completion bash|zsh|fish")
	}
	switch args[0] {
	case "bash":
		_, _ = io.WriteString(a.out, bashCompletion)
	case "zsh":
		fmt.Fprint(a.out, zshCompletion)
	case "fish":
		fmt.Fprint(a.out, fishCompletion)
	default:
		return fmt.Errorf("completion: unknown shell %q (bash, zsh or fish)", args[0])
	}
	return nil
}
