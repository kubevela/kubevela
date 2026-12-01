# A git server for the crate e2e suites: git's own git-http-backend behind
# lighttpd, serving smart HTTP without authentication, pushes included. It is
# test infrastructure only, built and loaded by "make e2e-git-server-image".
FROM alpine:3.22
RUN apk add --no-cache git git-daemon lighttpd
COPY lighttpd.conf /etc/lighttpd/git.conf
COPY entrypoint.sh /entrypoint.sh
EXPOSE 8080
ENTRYPOINT ["/entrypoint.sh"]
