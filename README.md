# scheff-coder

The coding agent for
[Scheff of Staff](https://github.com/scheff-of-staff/scheff-of-staff). It
takes a coding task from the vault, works it unattended in a sandbox
with a coding engine, runs the repository's own tests, pushes to a
branch of its own and opens a **draft pull request**. It never merges
and never touches `main`.

Design: [scheff-of-staff/docs/coding-agent.md](https://github.com/scheff-of-staff/scheff-of-staff/blob/main/docs/coding-agent.md).

**Status: phase C1 (service and sandbox) in progress; nothing runs
yet.** The phases are listed in the design.

## License

Apache License 2.0; see [LICENSE](LICENSE) and [NOTICE](NOTICE).
