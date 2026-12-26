#compdef domino
_domino() {
    local -a reply
    reply=("${(@f)$(command "${words[1]}" completion --query -- "${words[@]:1:$((CURRENT-1))}" 2>/dev/null)}")
    if [[ ${reply[1]} = files ]]; then
        _files
    else
        (( ${#reply} > 1 )) && compadd -- "${reply[@]:1}"
    fi
}
if [[ ${funcstack[1]} = _domino ]]; then
    _domino "$@"
elif [[ -o interactive ]]; then
    if (( ! $+functions[compdef] )); then
        autoload -Uz compinit
        compinit -D -i
    fi
    compdef _domino domino
fi
