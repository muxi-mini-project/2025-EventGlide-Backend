#!/usr/bin/bash
set -euo pipefail
umask 077
readonly dir=/root/eventglide state=/root/eventglide/.test-state
install -d -m 0755 "$dir"
install -d -m 0700 /root/.docker "$state"
printf '{}' > /root/.docker/config.json
printf 'services: {}\n' > "$dir/docker-compose.yaml"
printf 'RUNTIME=fixture\n' > "$dir/runtime.env"
chmod 0600 "$dir/runtime.env"
chmod 0644 "$dir/docker-compose.yaml"

# The public-key account has no writable key/home or Docker access.
useradd --system --user-group --home-dir /var/lib/eventglide-deploy --shell /bin/sh eventglide-deploy
passwd -l eventglide-deploy >/dev/null
install -d -o root -g root -m 0755 /var/lib/eventglide-deploy /var/lib/eventglide-deploy/.ssh
ssh-keygen -q -t ed25519 -N '' -f /tmp/test-ci-key
printf 'restrict,command="/usr/local/sbin/eventglide-ssh" %s\n' "$(cat /tmp/test-ci-key.pub)" > /var/lib/eventglide-deploy/.ssh/authorized_keys
chmod 0644 /var/lib/eventglide-deploy/.ssh/authorized_keys
ssh-keygen -A >/dev/null
install -d /run/sshd
visudo -cf /etc/sudoers
/usr/sbin/sshd -t
/usr/sbin/sshd
export SERVER=127.0.0.1 EVENTGLIDE_DEPLOY_SSH_KEY
EVENTGLIDE_DEPLOY_SSH_KEY=$(cat /tmp/test-ci-key)
export EVENTGLIDE_DEPLOY_KNOWN_HOSTS
EVENTGLIDE_DEPLOY_KNOWN_HOSTS="eventglide-ci-host $(cut -d' ' -f1,2 /etc/ssh/ssh_host_ed25519_key.pub)"
export VERSION=123abcd
printf '%s\n' "$EVENTGLIDE_DEPLOY_KNOWN_HOSTS" > /tmp/test-known-hosts
ssh_test() {
    ssh -F /dev/null -i /tmp/test-ci-key -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o HostKeyAlias=eventglide-ci-host -o UserKnownHostsFile=/tmp/test-known-hosts -o GlobalKnownHostsFile=/dev/null -T "$@"
}
fail() {
    if "$@" > /tmp/test-command-output 2>&1; then echo "Unexpected success" >&2; exit 1; fi
}
reset() {
    printf 'EVENT_GLIDE=abcdef0\nKEEP=preserved\n' > "$dir/.env"
    chmod 0600 "$dir/.env"
    echo abcdef0 > "$state/current"
    echo abcdef0 > "$state/pulled"
    echo healthy > "$state/health"
    echo "$1" > "$state/mode"
    : > "$state/calls"
}
assert_version() {
    [[ $(cat "$state/current") == "$1" ]]
    grep -Fxq "EVENT_GLIDE=$1" "$dir/.env"
    grep -Fxq 'KEEP=preserved' "$dir/.env"
    grep -Fxq 'RUNTIME=fixture' "$dir/runtime.env"
    [[ $(stat -c '%a %U:%G' "$dir/.env") == '600 root:root' ]]
}

reset success
ssh_test eventglide-deploy@127.0.0.1 check
[[ $(id -Gn eventglide-deploy) == eventglide-deploy ]]
sshd -T -C user=eventglide-deploy,host=localhost,addr=127.0.0.1 > /tmp/test-sshd-config
grep -Fxq 'disableforwarding yes' /tmp/test-sshd-config
sshd -T -C user=root,host=localhost,addr=127.0.0.1 > /tmp/test-root-sshd-config
grep -Fxq 'forcecommand none' /tmp/test-root-sshd-config
fail ssh_test eventglide-deploy@127.0.0.1 id
fail ssh_test eventglide-deploy@127.0.0.1 'deploy 123abcd; id'
fail ssh_test eventglide-deploy@127.0.0.1 'deploy 123abc'
fail ssh_test -o ExitOnForwardFailure=yes -R 0:127.0.0.1:22 eventglide-deploy@127.0.0.1 check
fail runuser -u eventglide-deploy -- /usr/bin/sudo -n /bin/sh -c id
fail runuser -u eventglide-deploy -- /usr/bin/sudo -n /usr/local/sbin/eventglide-deploy 123abcg
fail runuser -u eventglide-deploy -- /usr/bin/sudo -n /usr/local/sbin/eventglide-deploy 123abcd extra
fail runuser -u eventglide-deploy -- test -w "$dir/docker-compose.yaml"
fail runuser -u eventglide-deploy -- test -w /var/lib/eventglide-deploy/.ssh/authorized_keys
fail runuser -u eventglide-deploy -- test -r /root/.docker/config.json
VERSION='123abcd;id' fail /tests/deploy-remote.sh
SERVER='-oProxyCommand=id' fail /tests/deploy-remote.sh
EVENTGLIDE_DEPLOY_KNOWN_HOSTS='' fail /tests/deploy-remote.sh
ssh-keygen -q -t ed25519 -N '' -f /tmp/test-wrong-host
EVENTGLIDE_DEPLOY_KNOWN_HOSTS="eventglide-ci-host $(cut -d' ' -f1,2 /tmp/test-wrong-host.pub)" fail /tests/deploy-remote.sh
[[ ! -s "$state/calls" ]]  # all invalid requests stopped before pull/up
echo 'Denied arbitrary command, sudo, forwarding, injection and wrong host key'

reset success
/tests/deploy-remote.sh
assert_version 123abcd
[[ $(cat "$state/calls") == $'pull 123abcd\nup 123abcd' ]]
# Re-running the same healthy version does not pull/recreate again.
/tests/deploy-remote.sh
[[ $(cat "$state/calls") == $'pull 123abcd\nup 123abcd' ]]

reset pull_fail
fail /tests/deploy-remote.sh
assert_version abcdef0
[[ $(cat "$state/calls") == 'pull 123abcd' ]]
for mode in up_fail unhealthy; do
    reset "$mode"
    fail /tests/deploy-remote.sh
    assert_version abcdef0
    [[ $(cat "$state/health") == healthy ]]
    grep -Fq 'Rollback verified healthy' /tmp/test-command-output
    [[ $(cat "$state/calls") == $'pull 123abcd\nup 123abcd\nup abcdef0' ]]
done

# A signal during candidate startup and a second signal during rollback must
# not leave the candidate running or the persisted env pointing at it.
reset signal
/usr/local/sbin/eventglide-deploy "$VERSION" > /tmp/test-signal-output 2>&1 &
deploy_pid=$!
for _ in $(seq 1 100); do grep -Fxq 'up 123abcd' "$state/calls" && break; sleep 0.05; done
grep -Fxq 'up 123abcd' "$state/calls"
kill -TERM "$deploy_pid"
for _ in $(seq 1 100); do grep -Fxq 'up abcdef0' "$state/calls" && break; sleep 0.05; done
grep -Fxq 'up abcdef0' "$state/calls"
kill -TERM "$deploy_pid"
if wait "$deploy_pid"; then echo 'Interrupted deployment unexpectedly succeeded' >&2; exit 1; fi
assert_version abcdef0
[[ $(cat "$state/health") == healthy ]]
grep -Fq 'Rollback verified healthy' /tmp/test-signal-output

reset rollback_fail
fail /tests/deploy-remote.sh
grep -Fq 'rollback health not verified' /tmp/test-command-output
grep -Fxq 'EVENT_GLIDE=abcdef0' "$dir/.env"
reset wrong_repo
fail /tests/deploy-remote.sh
[[ ! -s "$state/calls" ]]
reset success
# A privileged execution must not inherit hostile shell or Docker/Compose settings.
printf 'touch /tmp/ambient-shell-injection\n' > /tmp/ambient.sh
BASH_ENV=/tmp/ambient.sh DOCKER_HOST=tcp://invalid DOCKER_CONTEXT=wrong COMPOSE_FILE=/tmp/evil HOME=/tmp \
    /usr/local/sbin/eventglide-deploy --check
[[ ! -e /tmp/ambient-shell-injection ]]
cp "$dir/.env" "$dir/.env.real"
rm "$dir/.env"
ln -s "$dir/.env.real" "$dir/.env"
fail /tests/deploy-remote.sh
rm "$dir/.env"
mv "$dir/.env.real" "$dir/.env"
printf 'EVENT_GLIDE=abcdef0\n' >> "$dir/.env"
fail /tests/deploy-remote.sh
reset success
chmod 0666 "$dir/docker-compose.yaml"
fail /tests/deploy-remote.sh
chmod 0644 "$dir/docker-compose.yaml"
chmod 0644 "$dir/.env"
fail /tests/deploy-remote.sh
chmod 0600 "$dir/.env"
chmod 0644 "$dir/runtime.env"
fail /tests/deploy-remote.sh
chmod 0600 "$dir/runtime.env"
[[ ! -s "$state/calls" ]]
exec 7>/run/eventglide-deploy/deploy.lock
flock -n 7
fail /tests/deploy-remote.sh
flock -u 7
[[ ! -s "$state/calls" ]]
echo 'All actual SSH/sudo/restricted deployment integration tests passed'
