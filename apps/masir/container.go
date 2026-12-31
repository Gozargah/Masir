package main

// A container has no service manager and usually no sudo. What the daemon may do there was
// decided when the container was created, so that is what the advice is about.
var (
	containerRootAdvice = advice{"The daemon keeps the rights that its container was created with. For TUN mode that is `docker run --user root --cap-add NET_ADMIN --device /dev/net/tun`, and `--user masir` for the daemon. Or use proxy mode:",
		[]string{"masir connect --proxy"}}
	containerTunAdvice = advice{"This container may not make a TUN device. Create it again with these options, or use `masir connect --proxy`:",
		[]string{"docker run --cap-add NET_ADMIN --device /dev/net/tun …"}}
)
