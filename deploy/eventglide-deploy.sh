#!/usr/bin/bash -p
# Install root:root 0755 at /usr/local/sbin/eventglide-deploy. Never run from a writable checkout.
set -euo pipefail
export LC_ALL=C
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
umask 077
readonly DEPLOY_DIR=/root/eventglide
readonly ENV_FILE=$DEPLOY_DIR/.env
readonly COMPOSE_FILE=$DEPLOY_DIR/docker-compose.yaml
readonly PROJECT=eventglide SERVICE=eventglide
readonly REPO=registry.cn-hangzhou.aliyuncs.com/muxi/event-glide
readonly LOCK_DIR=/run/eventglide-deploy
# Do not trust SSH/sudo caller's Docker context, HOME, plugins or Compose settings.
readonly -a DOCKER=(/usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root /usr/bin/docker --host unix:///var/run/docker.sock --config /root/.docker)

die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }
[[ $(id -u) == 0 ]] || die "must run as root"
[[ $# == 1 ]] || die "expected --check or a seven-character lowercase commit SHA"
[[ $1 == --check || $1 =~ ^[0-9a-f]{7}$ ]] || die "invalid deployment argument"
readonly requested=$1

protected() {
    local path=$1 type=$2 uid mode
    [[ ! -L $path ]] || die "symlink not allowed: $path"
    if [[ $type == dir ]]; then [[ -d $path ]] || die "missing directory: $path"
    else [[ -f $path ]] || die "missing file: $path"; fi
    read -r uid mode < <(stat -c '%u %a' -- "$path")
    if [[ $uid != 0 ]] || (( (8#$mode & 0022) != 0 )); then
        die "path is not root-controlled: $path"
    fi
    if [[ $type == private ]] && (( (8#$mode & 0077) != 0 )); then
        die "private file permissions are too broad: $path"
    fi
}
protected /root dir
protected "$DEPLOY_DIR" dir
protected "$ENV_FILE" private
protected "$DEPLOY_DIR/runtime.env" private
protected "$COMPOSE_FILE" file
protected /root/.docker dir
protected /root/.docker/config.json private

install -d -m 0700 -o root -g root -- "$LOCK_DIR"
protected "$LOCK_DIR" dir
exec 9>"$LOCK_DIR/deploy.lock"
flock -n 9 || die "another EventGlide deployment is running"

# Every invocation names the fixed project, fixed root-owned compose and selected service.
compose() {
    local envfile=$1; shift
    timeout --kill-after=5s 20s "${DOCKER[@]}" compose --project-directory "$DEPLOY_DIR" --project-name "$PROJECT" -f "$COMPOSE_FILE" --env-file "$envfile" "$@"
}
compose_with_timeout() {
    local duration=$1 envfile=$2; shift 2
    timeout --kill-after=10s "$duration" "${DOCKER[@]}" compose --project-directory "$DEPLOY_DIR" --project-name "$PROJECT" -f "$COMPOSE_FILE" --env-file "$envfile" "$@"
}
verify_image() {
    local envfile=$1 version=$2 image
    image=$(compose "$envfile" config --images "$SERVICE") || return 1
    [[ $image == "$REPO:$version" ]]
}
image_id() { timeout --kill-after=5s 15s "${DOCKER[@]}" image inspect --format '{{.Id}}' "$1"; }
container_snapshot() {
    local envfile=$1 cid
    cid=$(compose "$envfile" ps -q "$SERVICE") || return 1
    [[ $cid =~ ^[0-9a-f]{12,64}$ ]] || return 1
    timeout --kill-after=5s 15s "${DOCKER[@]}" inspect --format '{{.Config.Image}} {{.Image}} {{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}} {{index .Config.Labels "com.docker.compose.project"}} {{index .Config.Labels "com.docker.compose.service"}}' "$cid"
}
verify_running() {
    local envfile=$1 version=$2 expected_id=$3 sample image iid state health project service
    sample=$(container_snapshot "$envfile") || return 1
    read -r image iid state health project service <<< "$sample"
    [[ $image == "$REPO:$version" && $iid == "$expected_id" &&
       $state == running && $health == healthy && $project == "$PROJECT" && $service == "$SERVICE" ]]
}

# Precisely one canonical version entry; do not source .env or expose other settings.
old_version=$(awk -F= '/^EVENT_GLIDE=/{count++; value=substr($0,length("EVENT_GLIDE=")+1)} END{if(count!=1)exit 1;print value}' "$ENV_FILE") || die "expected exactly one EVENT_GLIDE entry"
[[ $old_version =~ ^[0-9a-f]{7}$ ]] || die "current .env version is invalid"
verify_image "$ENV_FILE" "$old_version" || die "Compose image does not match approved repository and current version"
old_id=$(image_id "$REPO:$old_version") || die "local rollback image is missing"
[[ $old_id =~ ^sha256:[0-9a-f]{64}$ ]] || die "invalid local rollback image id"
verify_running "$ENV_FILE" "$old_version" "$old_id" || die "current container not healthy or rollback image differs; inspect manually"

if [[ $requested == --check ]]; then
    printf 'EventGlide restricted deploy ready; healthy version %s\n' "$old_version"
    exit 0
fi
if [[ $requested == "$old_version" ]]; then
    printf 'EventGlide already healthy at %s\n' "$old_version"
    exit 0
fi

old_env="" new_env="" rollback_needed=0
cleanup() {
    local rc=$?
    trap - EXIT
    # Finish bounded recovery despite a second SSH disconnect or signal.
    trap '' HUP INT TERM PIPE
    set +e
    if (( rollback_needed )); then
        printf 'Deployment failed/interrupted; restoring %s\n' "$old_version" >&2
        if { compose_with_timeout 150s "$old_env" up -d --no-deps --no-build --pull never --wait --wait-timeout 120 "$SERVICE" &&
            verify_running "$old_env" "$old_version" "$old_id"; } > "$LOCK_DIR/rollback.log" 2>&1; then
            printf 'Rollback verified healthy at %s\n' "$old_version" >&2
        else
            printf 'ERROR: rollback health not verified; immediate manual intervention required (see /run/eventglide-deploy/rollback.log)\n' >&2
        fi
        # Restore previous intended version even if the rollback health check failed.
        if ! mv -fT -- "$old_env" "$ENV_FILE"; then
            printf 'ERROR: failed to restore previous .env; manual intervention required\n' >&2
            # Keep the backup for recovery.
            old_env=""
        fi
        rc=1
    fi
    [[ -z $old_env ]] || rm -f -- "$old_env"
    [[ -z $new_env ]] || rm -f -- "$new_env"
    exit "$rc"
}
trap cleanup EXIT
# A closed SSH output pipe must not kill this shell before rollback.
trap '' PIPE
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
old_env=$(mktemp "$DEPLOY_DIR/.eventglide-old.XXXXXX")
new_env=$(mktemp "$DEPLOY_DIR/.eventglide-new.XXXXXX")
cat "$ENV_FILE" > "$old_env"
awk -v version="$requested" '/^EVENT_GLIDE=/{print "EVENT_GLIDE=" version;next}{print}' "$ENV_FILE" > "$new_env"

verify_image "$new_env" "$requested" || die "candidate Compose image not approved"
# Pull first, while previous app is still healthy; never touch MySQL/Redis or prune images.
compose_with_timeout 180s "$new_env" pull "$SERVICE" || die "candidate image pull failed; running version untouched"
new_id=$(image_id "$REPO:$requested") || die "candidate image missing after pull"
[[ $new_id =~ ^sha256:[0-9a-f]{64}$ ]] || die "invalid candidate image id"

rollback_needed=1
compose_with_timeout 150s "$new_env" up -d --no-deps --no-build --pull never --wait --wait-timeout 120 "$SERVICE" || die "candidate startup failed"
verify_running "$new_env" "$requested" "$new_id" || die "candidate image/health verification failed"
# Only commit the persisted version after the exact pulled image is running healthy.
mv -fT -- "$new_env" "$ENV_FILE"
new_env=""
rollback_needed=0
printf 'EventGlide healthy at %s\n' "$requested"
