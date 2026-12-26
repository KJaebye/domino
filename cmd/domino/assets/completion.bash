# Domino Bash completion (Bash 3.2+)
_domino_complete() {
    local line mode reply quoted
    COMPREPLY=()
    reply=$(command "${COMP_WORDS[0]}" completion --query -- "${COMP_WORDS[@]:1:COMP_CWORD}" 2>/dev/null) || return 0
    mode=${reply%%$'\n'*}
    [ "$reply" != values ] || return 0
    if [ "$mode" = files ]; then
        reply=$(compgen -f -- "${COMP_WORDS[COMP_CWORD]}")
    else
        reply=${reply#*$'\n'}
    fi
    while IFS= read -r line; do
        if [ -n "$line" ]; then
            case "$line" in
                *[!a-zA-Z0-9_./:@%+=,-]*) quoted=${line//\'/\'\\\'\'}; quoted="'$quoted'";;
                *) quoted=$line;;
            esac
            COMPREPLY[${#COMPREPLY[@]}]=$quoted
        fi
    done <<< "$reply"
}
complete -F _domino_complete domino
