# Balanced subscription profiles

A balanced subscription entry represents one selectable profile. Masir keeps
its outbounds, routing rules, balancers, dial chains, and observatory settings.
Existing single-outbound subscription entries and active selections still
load through the single-outbound path.

## Routing

Masir first evaluates its own routing rules. When a rule selects a balanced
profile, that profile's native Xray router evaluates the connection against
the provider's rules in order. If none match, it uses the profile's first
outbound. Provider tags are scoped to the profile so multiple active and
pinned profiles can use the same names.

An internal loopback sends the routing decision back to the same profile
with the loopback's ingress tag. Missing ingress targets are rejected during
composition. Repeated steps or excessive hops are blocked before dispatch.
Loopbacks that require fresh payload sniffing and rules that distinguish
provider SOCKS and HTTP aliases remain unsupported.

## Switching and health checks

Masir installs the new profile's outbounds and observatory in the running
Xray instance, then publishes the new routing table. It can route immediately
through the provider's explicit fallback, or the first matching outbound in
provider order when no fallback is specified. Later connections use the
current observatory results. Unchanged observers keep their probe history.

The user controls the DNS resolver settings. Endpoint hostname changes
update bootstrap data live. Retired balanced profiles keep their handlers,
dial chains, and bootstrap hostnames while existing flows drain, subject to
a two-minute deadline and a cap of 256 retired handlers. Profile counters
track traffic at the dispatch boundary and exclude forced probes and chained
dials. Once a retired handler is gone, its counters are read a last time and
unregistered; the totals per server keep their bytes.

## Latency tests

Subscription tests use a sliding pool of up to eight isolated helper processes
across all callers. Bare outbounds, dial chains, full routing profiles and
balancers share this limit. When one config finishes, the next starts without
waiting for a batch's slowest member. Profiles retain their routing, DNS and
observatory; their outbounds are never flattened into a single shared router.

Each config still gets two attempts with an eight-second timeout per attempt.
A result is saved before it is reported, and cancellation kills and reaps the
helper without saving an interrupted probe as a failed server. Separate helpers
cost more memory than sharing an instance for bare outbounds, so the global
limit also applies to individual tests and simultaneous subscription requests.

At most two tests connect to the same server address at once, and tests in a batch start
up to 200 ms apart, so testing a subscription doesn't look like a scan or an attack. A
single test someone asked for goes ahead of any batch.

## Verification

The integration tests use synthetic profiles and loopback HTTP, TCP, and UDP
servers. They cover selection in both directions without a restart,
health-based fallback, provider rules and internal loopbacks, connection
draining, and the isolated latency worker.

Masir's own private requests (DNS over HTTPS, analytics, website icons) follow the
provider's rules only while those lead to a server. Where a rule would send one direct, the
profile's first server outbound takes it, and it is blocked if there is none.

## The order of servers

The order a person gives the servers of a subscription is only for showing them. A
provider subscription's file keeps the provider's order, and the person's lies beside it
in `subscriptions/order.json`, because a server that is gone is replaced by the first one
with its name at the provider, and servers that share a name are matched at a refresh by
which comes first there. The outbounds of a balanced profile are inside that profile, so
no move reaches them. My Servers has no provider and is never matched by name: its list is
reordered itself. A move therefore composes and applies nothing.

`order.json` has the order of the subscriptions too. My Servers comes first in it and a new
subscription last, until the person moves them. Earlier versions put My Servers after the
subscriptions that were there and saved that by themselves: an order from them that is purely
by age counts as never arranged, and My Servers is moved to the front once (`localPlaced`).

## Editing a subscription's server

The first edit makes two servers of one. The person's version keeps the ID, so the selection,
rules, favourites, the place in the list and the last latency stay with it. The provider's
version follows it under a new ID. Both are in the subscription's own file, and `editedFrom` in
the person's has the ID of the provider's. Further edits change the person's version in place.

A refresh matches the provider's servers among themselves and never touches an edited one,
whatever the provider changed, renamed or dropped. The edited server stays right before the
provider's version. When the provider drops that, the edited one stays behind the server it
followed; when the provider lists it again, they are together again.

An edited server is a server like any other for a latency test, for the fastest one and for
running. Only looking a server up by name passes over it, because names there are the provider's:
a rule pinned to a server that is gone, the replacement of a selected one, a setup file. The
balancer of a balanced profile is inside that profile, so an edit of the profile has its own.

Deleting an edited server, or saving the provider's own document in it, leaves the provider's
version, which takes the ID back. What was chosen for the server then holds for that one. If the
provider no longer has it, the server is gone, and a selected one runs on from its copy until
another is chosen.

A daemon from before this ignores `editedFrom`. It lists both servers and loses the mark when it
next writes the file; its next refresh then drops the edited one as a server the provider doesn't
have.
