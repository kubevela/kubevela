#!/bin/sh
# Creates an empty bare repository for each name in GIT_REPOS (space
# separated), open to anonymous pushes, then serves them in the foreground.
set -eu
mkdir -p /srv/www /srv/git
for name in ${GIT_REPOS:-crates}; do
  repo="/srv/git/$name.git"
  git init -q --bare "$repo"
  git -C "$repo" config http.receivepack true
done
exec lighttpd -D -f /etc/lighttpd/git.conf
