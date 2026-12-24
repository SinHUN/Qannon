# Qannon

Qannon is an independent, Docker-based browser app for exploring QANplatform node monitoring. Today it gives you a quick view of the public QAN TestNet and Qannon's own runtime.

## What you can do today

- **Check the TestNet.** Qannon checks the public RPC responder at startup. Start monitoring to track responding nodes and their response times. Qannon checks the latest block at most once every ten minutes during monitoring.
- **See Qannon's resource use.** Check uptime, CPU, and memory use, along with container resource limits where available.

![Qannon Overview showing QAN TestNet block and RPC measurements, local resource use, and observed RPC nodes](docs/images/qannon_readme_image_1.jpg)

## Plans for MainNet

QANplatform's public node-provider guide still lists MainNet hardware requirements and setup instructions as forthcoming. TestNet gives us a place to try out read-only monitoring while those details are pending. [Official QANplatform node-provider guide](https://learn.qanplatform.com/developers/node-providers)

Once the official tooling is available, we want to explore checks you can run before starting a node and monitoring you can use alongside it. We'd focus on the machine running the node, resource use, and network signals such as block progress and RPC availability.

Any integration would use documented read-only metrics and logs the operator chooses to share. Sensitive data would be removed before Qannon reads the logs. Node operations, wallets, keys, and signing stay with the operator's existing tools.

Plans may change after launch. If the official tooling covers the same needs, we may archive or remove this repository.

## Try it

[Build and run with Docker](docs/deployment.md#build-and-run-on-docker-desktop) · [Technical notes and development checks](docs/development.md)

## License

Qannon is licensed under the [MIT License](LICENSE).
