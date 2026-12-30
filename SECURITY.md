# Security

> [!CAUTION]
> [Report a vulnerability privately on GitHub](https://github.com/Velvet-Project/velvet/security/advisories/new).
> Even if you have a patch, keep the details out of public issues, pull requests, discussions
> and chat until a fix is available.

## What counts?

- A viewer can open a restricted library or see someone else's watch history.
- A revoked player credential still grants access to videos.
- A plugin can read files outside its permissions.
- The default Compose setup exposes an internal service.

This policy covers Velvet Server, the web app and gateway, our container images, Compose files
and scripts, SDKs and API specification. Report official Velvet plugin issues here too.

## What to send

Only the [latest release](https://github.com/Velvet-Project/velvet/releases) receives security fixes.
If you're running an older version, [update](https://github.com/Velvet-Project/velvet/blob/main/docs/install.md#later-updates)
and check again.

1. Which component and version or image tag did you test?
2. What could someone do, and what access would they need? Have you seen signs of exploitation?
3. How can we reproduce it? Include exact steps or a proof of concept you verified yourself.

Use synthetic media and test accounts. Remove real library details, viewing history, file paths,
addresses, device IDs, credentials and tokens from logs and screenshots.

We close unverified scanner and AI reports. Please describe the impact you confirmed.

## What happens next?

We'll reply as soon as we can, publish an advisory when a fix is available and ship container
fixes as new image tags. We'll credit you unless you prefer to stay anonymous.

## What's outside scope?

Report flaws in third-party plugins, identity providers, proxies, container runtimes and hosts
to their maintainers. Report problems in Velvet's handling of those integrations here.

We exclude traffic volume alone, deployments with sign-in disabled or internal services exposed
against our guidance, and issues requiring administrator or host access unless they cross a
boundary Velvet promises to enforce, such as the plugin sandbox.
