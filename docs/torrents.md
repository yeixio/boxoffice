# Torrents

Box Office can download torrents itself, beside its Usenet downloader. There
is no torrent app to set up: Box Office finds torrents on your Torznab
indexers, downloads them, shares them back for a while, and files them in the
library the same way as a Usenet download. It is off until you turn it on.

## Setting it up

1. Add a Torznab indexer in **Settings → Searching → Indexers** (Jackett and
   Prowlarr both give one per tracker). Indexers brought over by Move in are
   already there.
2. Open **Settings → Downloads → Torrents** and turn on **Download
   torrents**.
3. Forward the port on your router (see [The port](#the-port)). Torrents
   work without it, but more slowly, because only people who can take
   connections themselves can reach Box Office.

From then on searches, the RSS sync and the library patrol look at torrent
indexers too. **Choose a release** marks torrents, and says how many people
are sharing each one whole (seeders).

## Only through a VPN

Everyone sharing a torrent can see the internet address of everyone else
sharing it, and so can whoever watches public torrents. Usenet doesn't work
that way. So by default torrents only run through a VPN, and with none they
wait: nothing downloads or seeds, searches pass torrents over (so a Usenet
release is taken instead), and the Downloads page and the Settings card say
why. Everything else in Box Office carries on as usual.

### Setting up the VPN

Under **Settings → Downloads → Torrents**, **Your VPN** says which VPN to
use. Box Office connects to the first two by itself: there's nothing to
install, no app, container, secret or setting outside Box Office, and only
torrents go through it.

- **NordVPN.** Paste an access token and pick a country (or leave it on the
  nearest). To make a token: sign in at
  [my.nordaccount.com](https://my.nordaccount.com), open **NordVPN**, choose
  **Set up NordVPN manually**, enter the code NordVPN emails you, then
  **Generate new token** (choose **Doesn't expire**) and copy it. Box Office
  checks the token before saving, then fetches your WireGuard key
  (NordLynx) with it and connects to the server NordVPN recommends.
- **Another VPN service (WireGuard file).** Most VPN services make a
  WireGuard file for you: Proton VPN, Mullvad, Surfshark, Windscribe, IVPN,
  AirVPN, Private Internet Access (through their own tools) and many more.
  Sign in on their website, find WireGuard or manual setup, pick a server,
  download the `.conf` file, and choose it (or paste it) in Box Office.
  ExpressVPN doesn't offer WireGuard files.
- **A VPN already running on this computer.** For a VPN app or gluetun you
  run yourself: Box Office looks for the network it makes (`tun0`, `wg0`,
  `tap`, `ppp`, `utun`, `nordlynx`, `proton` and the like, or any
  point-to-point network), or the one named under **VPN network**, and
  checks that the internet is reached through it. Every torrent connection
  is tied to that network's address.

The token and the WireGuard file are kept in Box Office's database (and its
backups), like news server passwords, and are never shown again; paste a
new one to change it.

### How the built-in VPN works

Box Office runs WireGuard itself, in its own memory (the same code as the
official WireGuard apps, with its own small network stack), so it needs no
special permissions and works the same in Docker, Kubernetes or on a plain
computer. The torrent client's every connection (peers over TCP and uTP,
trackers, the DHT, and its name lookups) goes through that tunnel and
nowhere else; there's simply no other way out for it, so if the VPN drops,
nothing leaks. Usenet, metadata and the rest of Box Office use your normal
connection.

If the server stops answering for 5 minutes, or never answers, torrents
wait and Box Office connects again a minute later (to a new NordVPN
server). Changing the VPN restarts the torrent client on the new one once
nothing is downloading; seeding carries on after.

### The green check

The **Torrents** card shows a green check while the VPN is active, with the
VPN's name and the address other torrent users see (and its country), which
Box Office asks Cloudflare (`1.1.1.1/cdn-cgi/trace`) for through the VPN
every 15 minutes. **Check now** looks again at once. A red cross says what's
missing, such as a token NordVPN turned down or a server that doesn't
answer.

### Ports

Port forwarding on your router is turned off, since it can't reach the
VPN. Most VPN services don't forward a port to you (NordVPN, ExpressVPN,
Surfshark and Mullvad don't; ProtonVPN and Private Internet Access do).
Without one, torrents still work: Box Office reaches out to other people,
but people who can't take connections either can't reach it, so some
torrents are slower.

### gluetun on Kubernetes (optional)

You don't need this: the built-in VPN is simpler. But if you'd rather the
whole pod went through a VPN, the Helm chart can run
[gluetun](https://github.com/qdm12/gluetun) beside Box Office (`vpn.enabled`,
off by default). It needs a Kubernetes secret with the VPN service's key,
made **before** turning it on, or the pod won't start:

```sh
kubectl create secret generic boxoffice-vpn \
  --from-literal=WIREGUARD_PRIVATE_KEY='<key>'
```

```yaml
vpn:
  enabled: true
  provider: nordvpn       # gluetun's VPN_SERVICE_PROVIDER
  type: wireguard
  existingSecret: boxoffice-vpn
  countries: Netherlands  # optional
```

Then choose **A VPN already running on this computer** in Box Office.
Everything Box Office does goes through gluetun, except
`vpn.outboundSubnets` (the cluster's own addresses and `192.168.0.0/16`).

To run torrents without a VPN, turn **Only through a VPN** off. Then they
use your own connection, and your address is seen.

## Which release is picked

Quality and the profile's release preferences come first, as for Usenet.
Between two releases that are equally good:

- **Prefer Usenet** (on by default) takes the Usenet one.
- Between two torrents, the one more people share whole goes first.

A torrent with fewer seeders than **Fewest seeders** (1 by default) is turned
down with the reason, since it's slow or never finishes. You can still take it
yourself in **Choose a release**.

## Downloading

**At once** (3 by default) torrents download at the same time, beside Usenet
downloads, which don't wait for them. Torrents follow the same pause, speed
limit, speed schedule, keep-free space and data cap as Usenet downloads.

A torrent that finds nobody sharing it for 2 hours fails, and Box Office looks
for another release, as it does when a Usenet download is missing articles.

The files are kept in the hidden `.boxoffice-torrents` folder in the
downloads folder while they download and seed.

## Seeding

Once a torrent is downloaded its files are linked (or, on shares that can't
link, copied) into Box Office's work folder and filed in the library as usual,
while the torrent keeps sharing its own copy. **Downloads → Seeding** lists
the torrents sharing, how much each has sent and for how long.

Seeding stops at whichever comes first:

- **Seed until it's shared**: it has sent this many times its size (1 by
  default).
- **Or seed for**: this many hours (24 by default).

Neither ever stops before what the indexer asks for (Torznab's minimum ratio
and minimum seed time), which private trackers use to keep their members
sharing. Setting both to 0 stops as soon as it's downloaded, unless the
indexer asks for more. When seeding stops, the torrent's own copy of the files
is deleted. What went into the library stays. **Stop seeding** stops one now.

Seeding carries on after a restart. It pauses while downloads are paused (by
hand or by the speed schedule) or the data cap is reached, and the time paused
doesn't count toward **Or seed for**. What torrents send counts toward the
data cap. **Upload limit** caps the speed they send at.

## The port

Other people's torrent apps reach Box Office on port 6881, TCP and UDP. A
change of port takes effect when Box Office restarts.

On Kubernetes, the port must be reachable from outside the cluster, such as
with a `hostPort` on the container or a `NodePort`/`LoadBalancer` service for
both TCP and UDP, and then forwarded on the router to that address.

## Adding a torrent yourself

`POST /api/v1/downloads/torrent` takes a `.torrent` file or a magnet link as
the body, with an optional `?name=`. The **Add NZB** dialog doesn't take
torrents yet.

## Not done yet

- Handing torrents to qBittorrent, Deluge, Transmission or rTorrent. Those
  download apps are kept by Move in but not used.
- Web seeds (WebTorrent) and choosing which files of a torrent to fetch.
