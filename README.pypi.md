# Domino

Domino manages local and remote Mihomo services on macOS and Linux (Apple Silicon, x86-64 and Linux ARM64).

Install the Go CLI with `pipx install domino-proxy` or `python -m pip install domino-proxy`. The wheel includes native executables for all four targets so an installed host can deploy to other supported architectures. The source distribution requires Go 1.19 or later, Make and gzip.

Run `domino --version` and `domino --help` to verify the installation. Installing the package does not start a service or change your network settings. Run `domino-install` explicitly to initialize a local service.

[Usage and migration guide](https://github.com/KJaebye/domino/blob/main/docs/USAGE.md)
