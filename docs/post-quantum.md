# Post-quantum encryption

Someone who records your encrypted traffic today could, in principle, keep
it until a large quantum computer exists and decrypt it then. Post-quantum
encryption closes that door: the keys for each connection are agreed with a
method a quantum computer can't break (a hybrid of X25519 and ML-KEM,
called `X25519MLKEM768`).

Box Office does this by itself. There's nothing to turn on.

## Where it applies

- **News servers and indexers.** Every TLS connection Box Office makes
  offers post-quantum encryption: downloads from your news servers,
  searches and RSS sync on your indexers, and also TMDB, OMDb, subtitles,
  lists, mail and Matinee. It's used wherever the other side supports it.
  Whether a news server or indexer does is up to its provider; Box Office
  can't choose for them.
- **The address you open Box Office at.** Box Office usually sits behind a
  reverse proxy or a Kubernetes ingress that handles HTTPS. That proxy
  decides; see [Behind a reverse proxy](#behind-a-reverse-proxy).
- **Plain connections stay plain.** A news server or indexer reached
  without TLS (news servers on port 119, indexers at an `http://` address)
  isn't encrypted at all, post-quantum or otherwise. Anyone along the way
  can see what's downloaded or searched for. Turn on **TLS** for the news
  server in **Settings → Downloads → News servers** (usually port 563), and
  use the indexer's `https://` address, if the provider offers them.

### What it doesn't change

- **Certificates** are still signed the classic way, because public
  certificate authorities such as Let's Encrypt don't issue post-quantum
  certificates yet. A signature only has to hold while a connection is being
  made, so it can't be broken later from a recording.
- **Passkeys** use the keys your phone, computer or security key makes
  (ECDSA, Ed25519 or RSA); browsers and operating systems decide those.
- **Push notifications** to phones and browsers are encrypted the way the
  Web Push standard says (ECDH on P-256); they travel inside the push
  service's HTTPS, which offers post-quantum encryption like every other
  connection.
- **Single sign-on** checks the provider's signatures (RSA or ECDSA) the
  way OpenID Connect says. Those protect a sign-in while it happens, not
  recorded traffic.

These will follow when the standards and platforms they depend on move.

## Check it in Settings

**Settings → System → Post-quantum encryption** connects, the way Box
Office's own clients do, to the HTTPS address you opened Settings at, each
news server and each indexer, and lists what each agreed on:

<img src="images/post-quantum.webp" width="60%" alt="The Post-quantum encryption card: partly on, with this address and the main news server post-quantum, a backup news server not encrypted and an indexer on standard encryption">

- **On:** everything checked uses post-quantum encryption.
- **Partly on:** some do and some don't. Those marked **Standard** decide:
  the news server or indexer's provider, or the reverse proxy in front of
  Box Office.
- **Off:** none do yet.
- **Couldn't check:** Box Office couldn't connect, for example because the
  address only works from outside your network.
- **Not in use:** there's nothing to check yet.

Only the handshake happens: nothing is sent after it and nobody signs in.
Results are kept for two minutes. API: `GET /api/v1/encryption`.

To check an address yourself, open Box Office in Chrome, open **Developer
tools → Privacy and security**, and look at **Connection**: it says
`X25519MLKEM768`. With OpenSSL 3.5 or later:

```sh
openssl s_client -connect boxoffice.example.com:443 -groups X25519MLKEM768 -tls1_3 </dev/null | grep group
```

prints `Negotiated TLS1.3 group: X25519MLKEM768`.

## Behind a reverse proxy

When a reverse proxy or ingress handles HTTPS for Box Office, post-quantum
encryption depends on it. Certificates from Let's Encrypt (through
cert-manager or the proxy's own ACME) work unchanged; only the key exchange
matters.

- **Traefik 3** and **Caddy 2.10 and later** use it by default. Don't set
  `curvePreferences` (Traefik) or `curves` (Caddy) unless the list starts
  with `X25519MLKEM768`.
- **nginx** and **HAProxy** use it when they're built with OpenSSL 3.5 or
  later; check with `nginx -V` or `haproxy -vv`. Leave `ssl_ecdh_curve`
  unset, or start it with `X25519MLKEM768`. On RHEL 9 and similar, also run
  `update-crypto-policies --set DEFAULT:PQ`.
- **Cloud load balancers and tunnels** that end HTTPS themselves have their
  own settings; look for "post-quantum" or "ML-KEM" in their documentation.

## For developers

`internal/tlscheck` holds the check and its guard tests: a handshake with a
default Go TLS server must agree on `X25519MLKEM768`, and no non-test Go
file may set `CurvePreferences`, which would drop it. The news server client
has its own test (`internal/usenet/nntp/keyexchange_test.go`).
