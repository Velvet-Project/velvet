#!/usr/bin/env bash
# Optional Linux Docker host tuning for a high-latency, directly connected
# reverse proxy. Run again after Web is recreated. See docs/operations/http3.md.
set -euo pipefail
fail() { echo "$*" >&2; exit 1; }
[[ $# == 3 && $1 =~ ^(apply|remove|status)$ ]] || fail "Usage: $0 apply|remove|status WEB_CONTAINER PROXY_IPV4"
action=$1 web=$2 peer=$3
[[ $web =~ ^[[:alnum:]][[:alnum:]_.-]*$ ]] || fail 'Invalid container name'
[[ $peer =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] || fail 'Expected an IPv4 address'
read -r pid service mode < <(docker inspect --type container --format '{{.State.Pid}} {{index .Config.Labels "com.docker.compose.service"}} {{.HostConfig.NetworkMode}}' "$web")
[[ $service == velvet-web && $pid -gt 1 && $mode != host && $mode != container:* ]] || fail 'Expected a running Velvet Web container with its own network'
# Pin the namespace before checking it so a concurrent restart cannot redirect the operation.
exec 9<"/proc/$pid/ns/net"
[[ ! /proc/self/fd/9 -ef /proc/1/ns/net && ! /proc/self/fd/9 -ef /proc/self/ns/net ]] || fail 'Refusing host networking'
[[ $(docker inspect --type container --format '{{.State.Pid}}' "$web") == "$pid" ]] || fail 'Web restarted'
net() { nsenter --net=/proc/self/fd/9 -- "$@"; }
route=$(net ip -4 -o route get "$peer")
read -r dst label dev tag src _ <<< "$route"
[[ $dst == "$peer" && $label == dev && $tag == src && $dev != lo ]] || fail 'Expected a directly attached proxy'
current=$(net ip -4 -o route show exact "$peer/32")
# Tag only this host route. Never replace or delete a pre-existing route.
ours() {
    [[ ${current%"${current##*[![:space:]]}"} == "$peer dev $dev proto 199 scope link src $src initcwnd 48" ]]
}
case $action in
    apply)
        if [[ -z $current ]]; then
            net ss -Hnt state established '( sport = :3000 )' | awk -v peer="$peer" '
                {split($NF, addr, ":"); if (addr[1] == peer) found=1}
                END {exit !found}' || fail 'No active Web connection from this proxy'
            net ip -4 route add "$peer/32" dev "$dev" proto 199 scope link src "$src" initcwnd 48
        else
            ours || fail 'A different host route already exists'
        fi
        ;;
    remove)
        if [[ -n $current ]]; then
            ours || fail 'Refusing to remove a different route'
            net ip -4 route del "$peer/32" dev "$dev" proto 199 scope link src "$src" initcwnd 48
        fi
        ;;
esac
net ip -4 route get "$peer"
