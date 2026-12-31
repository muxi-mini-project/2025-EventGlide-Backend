# Disposable integration test only; no production Docker socket or credentials.
FROM ubuntu:22.04
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends bash ca-certificates openssh-server sudo util-linux && rm -rf /var/lib/apt/lists/* && rm -f /etc/ssh/ssh_host_*_key*
COPY deploy/eventglide-deploy.sh /usr/local/sbin/eventglide-deploy
COPY deploy/eventglide-ssh.sh /usr/local/sbin/eventglide-ssh
COPY deploy/eventglide-deploy.sudoers /etc/sudoers.d/eventglide-deploy
COPY deploy/eventglide-deploy.sshd.conf /etc/ssh/sshd_config.d/60-eventglide-deploy.conf
COPY scripts/deploy-remote.sh /tests/deploy-remote.sh
COPY deploy/tests/docker-mock.sh /usr/bin/docker
COPY deploy/tests/integration.sh /tests/integration.sh
RUN chmod 0755 /usr/local/sbin/eventglide-deploy /usr/local/sbin/eventglide-ssh /usr/bin/docker /tests/*.sh && chmod 0440 /etc/sudoers.d/eventglide-deploy
CMD ["bash", "/tests/integration.sh"]
