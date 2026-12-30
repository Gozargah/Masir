# Containers and Linux without systemd

`masir daemon enable` installs the service where systemd or OpenRC runs the machine. Any
other Linux, and a container that boots nothing but one program, runs the daemon in the
foreground.

## Alpine and OpenRC

Install the CLI as in the [README](../README.md#2-standalone-cli-without-gui), then:

```sh
apk add nftables          # TUN mode needs it for DNS
masir daemon enable       # as the account that uses masir
```

On a server where you log in as root, that is root, and the service then serves root. A
regular account needs `sudo` or `doas` for it; without either, run
`masir daemon enable --user <uid>` as root, with that account's uid.

Masir uses `sudo` when it is installed and allows the account, and `doas` otherwise. A rule such as `permit persist :wheel`
in `/etc/doas.conf` is enough. `doas` asks once per masir command, as `persist` belongs to the
shell that ran it. Without a terminal neither tool can ask for a password, and masir says so:
scripts need a `nopass` rule, or `NOPASSWD` for `sudo`. A rule for `cmd masir` alone covers
installing and removing the service, but not starting it: that runs `rc-service` or
`systemctl`.

The service is `/etc/init.d/masird`, in the default runlevel, and runs under OpenRC's
`supervise-daemon`: a crash brings it back, a stop is bounded, and `masir daemon stop` leaves
it stopped until the next boot. Its output is in `/var/log/masird.log`. An update writes the
script again when it changes, so changes of your own are lost.

The daemon has the same five capabilities as under systemd, and can't gain privileges.
OpenRC has nothing like systemd's `ProtectSystem`, `PrivateTmp` and `ProtectControlGroups`,
so `/usr`, `/etc` and `/tmp` are writable for it. An OpenRC that was built without
capabilities can't limit them; the service says so when it starts.

## Containers

There is no published image. This one takes the files of the release archive
`masir-cli-linux-<version>-<arch>.tar.gz`:

```dockerfile
FROM alpine:3.23
RUN apk add --no-cache nftables && adduser -D -u 1000 masir && install -d -o masir -g masir /home/masir/.config/masir
COPY masir geoip.dat geosite.dat /usr/local/bin/
USER masir
VOLUME /home/masir/.config/masir
EXPOSE 7890
CMD ["masir", "daemon", "run"]
```

```sh
docker build -t masir .
```

The volume keeps subscriptions, rules and settings, and whether masir was on.

### Proxy mode

It needs no privileges:

```sh
docker run -d --name masir --restart unless-stopped \
  --cap-drop ALL --security-opt no-new-privileges \
  -v masir:/home/masir/.config/masir -p 127.0.0.1:7890:7890 masir

docker exec masir masir sub add https://example.com/your-subscription
docker exec -it masir masir use
docker exec masir masir settings set allowLan true   # listen beyond the container's loopback
docker exec masir masir connect --proxy
```

The proxy has no password. Publish the port on `127.0.0.1`, as here, or only where you trust
everyone.

### TUN mode

This routes the container's own traffic, and that of containers that join its network with
`--network container:masir`:

```sh
docker run -d --name masir --restart unless-stopped \
  --user root --cap-add NET_ADMIN --cap-add SYS_PTRACE --device /dev/net/tun \
  --sysctl net.ipv4.conf.all.rp_filter=2 --dns 1.1.1.1 \
  -v masir:/home/masir/.config/masir masir masir daemon run --user masir

docker exec -u masir masir masir sub add https://example.com/your-subscription
docker exec -u masir -it masir masir use
docker exec -u masir masir masir connect
```

| Option | Without it |
|---|---|
| `--user root`, and `--user masir` for the daemon | no TUN mode: only a root daemon makes the device |
| `--cap-add NET_ADMIN`, `--device /dev/net/tun` | the tunnel doesn't start |
| `--cap-add SYS_PTRACE` | app rules never match; leave it out if you have none |
| `--sysctl net.ipv4.conf.all.rp_filter=2` | nothing gets out where the host filters strictly, as Alpine does (`rp_filter` is 1). Ubuntu uses 2 and works without it |
| `--dns 1.1.1.1` | on a network that you created, names are looked up outside the tunnel |

The last one is about Docker's own resolver, `127.0.0.11`, which containers on such a network
use. It asks the host's name servers from the host, where Masir can't see it. With `--dns` it
asks from inside the container, and Masir answers. The default bridge doesn't have that
resolver.

The CLI has to run as the user that the daemon serves, hence `docker exec -u masir`. Root is
told whose masir it is.

### As root

An image without a `USER`, as most are, runs everything as root. Masir then serves root: name
it in the command, because a root daemon that isn't told whom it serves refuses to start.

```dockerfile
CMD ["masir", "daemon", "run", "--user", "0"]
```

`docker exec masir masir …` needs no `-u`, and the settings to keep in a volume are in
`/root/.config/masir`. Proxy mode needs no capability here either; for TUN mode add the options
above, without `--user masir`. In a container that runs something else, `masir connect --proxy`
starts a daemon in the background, which ends with the container.

### Running it

- `docker stop` ends the daemon cleanly and `docker logs` has its output. The daemon exits
  with 0 after a stop and with 1 when it can't start.
- `masir daemon stop` ends the container. `masir daemon restart` is refused; use
  `docker restart`.
- `masir update` is refused: the new program would last until the container is created again,
  and then the older one meets the newer one's data. Build the image with the new release.
  `masir update --check` works.
- Geo data is part of the image too. As root, `masir update geo` replaces it until the
  container is created again.
- A container that boots systemd or OpenRC is like any other machine: use
  `masir daemon enable`.

`bash scripts/lima-test.sh --containers` tests this page's image and options; see
[lima.md](lima.md).
