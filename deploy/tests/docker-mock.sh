#!/usr/bin/bash
# Deliberately no real Docker; assert the constrained command contract in a disposable container.
set -euo pipefail
readonly dir=/root/eventglide REPO=registry.cn-hangzhou.aliyuncs.com/muxi/event-glide
readonly state=$dir/.test-state
[[ $1 == --host && $2 == unix:///var/run/docker.sock && $3 == --config && $4 == /root/.docker ]] || exit 90
shift 4
[[ $(id -u) == 0 ]] || exit 91
[[ $HOME == /root && -z ${DOCKER_HOST:-} && -z ${DOCKER_CONTEXT:-} && -z ${COMPOSE_FILE:-} && -z ${COMPOSE_PROJECT_NAME:-} ]] || exit 103
iid() { printf 'sha256:%s\n' "$(printf '%s' "$1" | sha256sum | cut -d' ' -f1)"; }
current=$(cat "$state/current")
mode=$(cat "$state/mode")
case $1 in
    image)
        [[ $2 == inspect && $3 == --format && $4 == '{{.Id}}' && $5 =~ ^$REPO:([0-9a-f]{7})$ ]] || exit 92
        version=${BASH_REMATCH[1]}
        [[ $version == "$current" || $version == "$(cat "$state/pulled")" || $version == abcdef0 ]] || exit 93
        iid "$version"
        ;;
    inspect)
        [[ $2 == --format && $4 == 0123456789abcdef ]] || exit 94
        health=$(cat "$state/health")
        printf '%s:%s %s running %s eventglide eventglide\n' "$REPO" "$current" "$(iid "$current")" "$health"
        ;;
    compose)
        shift
        [[ $1 == --project-directory && $2 == "$dir" && $3 == --project-name && $4 == eventglide && $5 == -f && $6 == "$dir/docker-compose.yaml" && $7 == --env-file && $8 == "$dir/"* ]] || exit 95
        ef=$8; shift 8
        version=$(sed -n 's/^EVENT_GLIDE=//p' "$ef")
        [[ $version =~ ^[0-9a-f]{7}$ ]] || exit 96
        case $1 in
            config)
                [[ "$*" == "config --images eventglide" ]] || exit 97
                if [[ $mode == wrong_repo ]]; then echo "unapproved.example/app:$version"; else echo "$REPO:$version"; fi
                ;;
            ps)
                [[ "$*" == "ps -q eventglide" ]] || exit 98
                echo 0123456789abcdef
                ;;
            pull)
                [[ "$*" == "pull eventglide" ]] || exit 99
                echo "pull $version" >> "$state/calls"
                [[ $mode != pull_fail ]] || exit 1
                echo "$version" > "$state/pulled"
                ;;
            up)
                [[ "$*" == "up -d --no-deps --no-build --pull never --wait --wait-timeout 120 eventglide" ]] || exit 100
                echo "up $version" >> "$state/calls"
                echo "$version" > "$state/current"
                echo healthy > "$state/health"
                if [[ $version != abcdef0 ]]; then
                    case $mode in
                        up_fail|rollback_fail) echo unhealthy > "$state/health"; exit 1 ;;
                        unhealthy) echo unhealthy > "$state/health" ;;
                        signal) echo unhealthy > "$state/health"; sleep 1; exit 1 ;;
                    esac
                elif [[ $mode == rollback_fail ]]; then
                    echo unhealthy > "$state/health"; exit 1
                elif [[ $mode == signal ]]; then
                    sleep 1
                fi
                ;;
            *) exit 101 ;;
        esac
        ;;
    *) exit 102 ;;
esac
