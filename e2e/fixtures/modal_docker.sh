#!/bin/sh
# `docker` for a Modal sandbox (fixtures/modal_host.py bakes it into the image as /usr/local/bin/docker). The sandbox IS
# the stock container platforms/container.py would have started, so the few docker verbs ContainerDevice uses are done
# in place: `exec` runs the command here, `cp` copies, `rm` forgets the box. Any other verb fails loudly.
state=/var/lib/e2e-box
verb=$1; shift
case "$verb" in
info|pull) exit 0 ;;
image) echo "stock@sha256:modal-sandbox"; exit 0 ;;
run)
  name=; hostname=; main=
  while [ $# -gt 0 ]; do
    case "$1" in
      --name) name=$2; shift 2 ;;
      --hostname) hostname=$2; shift 2 ;;
      --user|--label) shift 2 ;;
      -d|--init) shift ;;
      sh) shift 2; main=$1; shift ;;  # IMAGE was consumed as an unknown word below; `sh -c MAIN`
      *) shift ;;
    esac
  done
  mkdir -p "$state" && : > "$state/$name"
  [ -n "$hostname" ] && hostname "$hostname" 2>/dev/null
  nohup sh -c "$main" > /dev/null 2>&1 < /dev/null &
  echo "$name"; exit 0 ;;
exec)
  user=; detach=; privileged=
  set --  "$@"
  envs=
  while [ $# -gt 0 ]; do
    case "$1" in
      -i|-t|-it) shift ;;
      -d) detach=1; shift ;;
      --privileged) shift ;;
      -u) user=$2; shift 2 ;;
      -e) envs="$envs $2"; shift 2 ;;
      *) break ;;
    esac
  done
  shift  # the container's name
  if [ -n "$user" ] && [ "$user" != 0 ] && [ "$user" != root ]; then
    set -- runuser -u "$user" -- env $envs "$@"
  else
    set -- env $envs "$@"
  fi
  if [ -n "$detach" ]; then nohup "$@" > /dev/null 2>&1 < /dev/null & exit 0; fi
  exec "$@" ;;
cp) cp "$1" "${2#*:}"; exit $? ;;
rm) while [ $# -gt 0 ]; do case "$1" in -*) shift ;; *) rm -f "$state/$1"; shift ;; esac; done; exit 0 ;;
ps)
  while [ $# -gt 0 ]; do case "$1" in --filter) n=${2#name=^}; n=${n%\$}; shift 2 ;; *) shift ;; esac; done
  [ -e "$state/$n" ] && echo box; exit 0 ;;
inspect) [ -e "$state/$(for a in "$@"; do last=$a; done; echo "$last")" ] && echo true || echo false; exit 0 ;;
logs) tail -n 200 /var/log/pbe2e/daemon.log 2>/dev/null; exit 0 ;;
*) echo "docker $verb: not supported in a Modal sandbox" >&2; exit 125 ;;
esac
