#!/usr/bin/bash -p
# Install root:root 0755 at /usr/local/sbin/eventglide-ssh.
set -euo pipefail
export LC_ALL=C
original=${SSH_ORIGINAL_COMMAND:-}
if [[ $original == check ]]; then
    exec /usr/bin/sudo -n /usr/local/sbin/eventglide-deploy --check
elif [[ $original =~ ^deploy\ ([0-9a-f]{7})$ ]]; then
    exec /usr/bin/sudo -n /usr/local/sbin/eventglide-deploy "${BASH_REMATCH[1]}"
fi
printf 'Only check or deploy <seven lowercase hex characters> is permitted\n' >&2
exit 64
