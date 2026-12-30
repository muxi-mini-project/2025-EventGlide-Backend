#!/usr/bin/env bash
set -euo pipefail

tag="${1:?usage: push-image.sh IMAGE}"
attempts="${PUSH_ATTEMPTS:-3}"
attempt_timeout="${PUSH_TIMEOUT:-8m}"
retry_delay="${PUSH_RETRY_DELAY:-5}"
kill_after="${PUSH_KILL_AFTER:-15s}"

for ((i = 1; i <= attempts; i++)); do
    echo "Push attempt $i/$attempts (timeout $attempt_timeout)"
    # 普通非 TTY 输出即可。单次连接卡死时必须留出后续重试的预算。
    if timeout --kill-after="$kill_after" "$attempt_timeout" docker push "$tag"; then
        echo "Push succeeded on attempt $i"
        exit 0
    else
        rc=$?
        echo "Push attempt $i failed (exit $rc)" >&2
    fi
    if ((i < attempts)); then
        sleep "$retry_delay"
    fi
done

echo "ERROR: Failed to push image after $attempts attempts" >&2
exit 1
