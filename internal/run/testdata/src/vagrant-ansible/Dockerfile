# The machine's image, pwrt-ans-guest: sshd and python3 for ansible, and
# Vagrant's insecure public key (keys/vagrant.pub in the vagrant gem) for the
# vagrant user.
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends openssh-server python3 sudo >/dev/null && rm -rf /var/lib/apt/lists/* \
 && mkdir -p /run/sshd && useradd -m -s /bin/bash vagrant && echo 'vagrant ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/vagrant \
 && mkdir -p /home/vagrant/.ssh
COPY vagrant.pub /home/vagrant/.ssh/authorized_keys
RUN chown -R vagrant /home/vagrant/.ssh && chmod 700 /home/vagrant/.ssh && chmod 600 /home/vagrant/.ssh/authorized_keys
EXPOSE 22
CMD ["/usr/sbin/sshd", "-D", "-e"]
