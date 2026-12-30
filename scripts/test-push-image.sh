#!/usr/bin/env bash
set -euo pipefail
dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
export PATH="$dir:$PATH"
export PUSH_ATTEMPTS=3 PUSH_TIMEOUT=1s PUSH_RETRY_DELAY=0 PUSH_KILL_AFTER=1s
export COUNT_FILE="$dir/count"
cat > "$dir/docker" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
[[ "$*" == "push example/image:test" ]]
n=0
if [[ -f "$COUNT_FILE" ]]; then read -r n < "$COUNT_FILE"; fi
n=$((n + 1))
echo "$n" > "$COUNT_FILE"
case "$MODE" in
    success) exit 0 ;;
    retry) [[ "$n" -ge 2 ]] ;;
    timeout) if [[ "$n" -eq 1 ]]; then sleep 10; fi ;;
    ignore-term) if [[ "$n" -eq 1 ]]; then trap '' TERM; sleep 10; fi ;;
    failure) exit 1 ;;
    *) exit 2 ;;
esac
MOCK
chmod +x "$dir/docker"
script="$(dirname "$0")/push-image.sh"
export MODE=success
bash "$script" example/image:test
[[ $(cat "$COUNT_FILE") == 1 ]]
rm "$COUNT_FILE"
export MODE=retry
bash "$script" example/image:test
[[ $(cat "$COUNT_FILE") == 2 ]]
rm "$COUNT_FILE"
export MODE=timeout
bash "$script" example/image:test
[[ $(cat "$COUNT_FILE") == 2 ]]
rm "$COUNT_FILE"
export MODE=ignore-term
bash "$script" example/image:test
[[ $(cat "$COUNT_FILE") == 2 ]]
rm "$COUNT_FILE"
export MODE=failure
if bash "$script" example/image:test; then
    echo "Unexpected publish success" >&2
    exit 1
fi
[[ $(cat "$COUNT_FILE") == 3 ]]
echo "All publish retry tests passed"
