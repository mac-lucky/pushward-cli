# The machine's image, pwrt-ans-guest: sshd and python3 for ansible, and
# Vagrant's insecure public key (keys/vagrant.pub in the vagrant gem) for the
# vagrant user.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends openssh-server python3 sudo >/dev/null && rm -rf /var/lib/apt/lists/* \
 && mkdir -p /run/sshd && useradd -m -s /bin/bash vagrant && echo 'vagrant ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/vagrant \
 && mkdir -p /home/vagrant/.ssh
COPY vagrant.pub /home/vagrant/.ssh/authorized_keys
RUN chown -R vagrant /home/vagrant/.ssh && chmod 700 /home/vagrant/.ssh && chmod 600 /home/vagrant/.ssh/authorized_keys
EXPOSE 22
CMD ["/usr/sbin/sshd", "-D", "-e"]
