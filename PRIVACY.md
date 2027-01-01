# Privacy

In short: spindle sends nothing.

Spindle itself opens a network connection only for these cases:

- The forge adapter.
- git remote operations on the user's remotes.
- The user's notification webhook.
- The binary download by the installer and the plugin shim.
- Tool installs that the user consents to.

Commands that the user configures open their own connections. These commands are gates, the executor and merge-gate helpers, and the harness.

Spindle has no telemetry. Task history and status data stay local in your repository.
