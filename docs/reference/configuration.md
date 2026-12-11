---
title: Configuration reference
status: current
summary: Every configuration option, its default, and its effect.
---

# Configuration reference

cocon has no config file; runtime settings come from
[environment variables](environment.md). Command-line flags:

| Command | Flag | Default | Description |
|---------|------|---------|-------------|
| `cocon serve` | `--role` | `all` | Process role: `api`, `worker`, `scheduler` or `all`. |

Commands: `cocon serve`, `cocon migrate up|down|status`, `cocon version`.
