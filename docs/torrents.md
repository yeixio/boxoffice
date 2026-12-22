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

## Your internet address

Everyone sharing a torrent can see the internet address of everyone else
sharing it, and so can whoever watches public torrents. Usenet doesn't work
that way. If that matters to you, run Box Office behind a VPN (for example a
[gluetun](https://github.com/qdm12/gluetun) sidecar on Kubernetes) and
forward the port through the VPN, if it allows that.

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
