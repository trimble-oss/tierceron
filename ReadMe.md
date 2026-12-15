
## License
[LICENSE](LICENSE)

# Tierceron

[![GitHub release](https://img.shields.io/github/release/trimble-oss/tierceron.svg?style=flat-square)](https://github.com/trimble-oss/tierceron/releases/latest)
[![Go Report Card](https://goreportcard.com/badge/github.com/trimble-oss/tierceron)](https://goreportcard.com/report/github.com/trimble-oss/tierceron)
[![PkgGoDev](https://img.shields.io/badge/go.dev-docs-007d9c?logo=go&logoColor=white&style=flat-square)](https://pkg.go.dev/github.com/trimble-oss/tierceron)

## What is it?
Tierceron is a [encrypted configuration management system](https://en.wikipedia.org/wiki/Microservices) created for managing configurations and secrets used in microservices in Vault (by Hashicorp).  It is written in [Go](https://go.dev/), using Apache [Dolthub](https://github.com/dolthub/go-mysql-server) (Tierceron Flume: provides integrated flows), [G3n](http://g3n.rocks/) (integrated visualization), [Kubernetes](https://kubernetes.io/) (Tierceron Shell: integrated cloud agent secure shell), and Hashicorp [Vault](https://www.hashicorp.com/products/vault) (data and secrets encryption).

This suite of tools provides functionality for creating, reading, and updating configurations over multiple environments (presently dev, QA, RQA, and staging).  If you have a Vault token with the right permissions for the right environment, you can read configurations for that environment.  Presently, only the root token can be used to actually create and update changes to the stored configurations (this should probably be changed).  Support has also been recently prototyped (2019 hackathon) to provide in memory configurations via a supporting shared library, dll, or dynamic library.

## Why❓
* Because Configuration Management is a pain.  I wanted to be able to switch between development and QA and any other environment with a single call for all my microservices.  With these tools, I can now do that.
* We wanted a system that worked transparently from dev -> QA -> staging -> production.
* Wanted a fun project for our interns to work on over the summer.
* Since Tierceron is written all in go, the services involved are very stable and tiny.  All configurations may be managed on a small EC2/virtual machine running anywhere from locally to AWS/Azure backed by an encrypted and backed up database.
* Coding in go is a dream.  If I could code an entire system in go, I would do it in a snap.

## Key Features
- This project follows a [GitFlow](https://www.atlassian.com/git/tutorials/comparing-workflows/gitflow-workflow) model for development and release.
- Encrypted configurations store in Vault backed by encrypted mysql.
- Highly stable Vault service that can run on something as small as a t2 micro in AWS or something similar in Azure for example.
- Tools: 
    * trcconfig -- for reading configurations
    * trcinit -- for initializing a configuration set over multiple projects.
    * trcx -- for extracting seed data that can be managed locally separate from the configuration templates.
    * trcpub -- for publishing template changes. It follows template directory and file symlinks, retaining their visible paths in Vault; symlink cycles and broken links are errors. Inside the trcshz kernel, symlinks are skipped as before.
      Add `-repairMappings` to restore missing or deleted template parent mappings. Without this flag, publishing never creates mappings.
      Live mapping records (including custom bindings) are preserved in full; missing keys within live records are not repaired.
      Bare `{{.key}}` fields link to `super-secrets/<service>`, while `{{or .key "default"}}` fields link to that template's published `values` record.
      Repair never reads or writes secret values, but normal template/default publication still occurs.
      Repair uses existing Vault read/write methods without changing the secret/memlock layer.
      Do not run it alongside other mapping writers: the existence check and write are not atomic. Read/write failures are reported.
      The token additionally needs read and write permissions on the parent template's KVv2 data path.
      Inference for missing records supports simple top-level fields and `or` defaults; unsupported actions fail rather than guessing.
      Common and certificate (`.mf.tmpl`) mappings are skipped and logged. Deleted custom bindings cannot be inferred and must be restored explicitly with a seed.

      If existing service secrets extract as placeholders because a template parent mapping is missing, run from the directory containing `trc_templates`. Replace `Project/Service` and `Service` with the relevant template project and service:

      ```sh
      trcpub -env=dev -token="$VAULT_TOKEN" -addr="$VAULT_ADDR" -templateFilter=Project/Service -repairMappings
      trcx -env=dev -token="$VAULT_TOKEN" -addr="$VAULT_ADDR" -serviceFilter=Service
      ```

    * nc.so -- for dynamically loading configurations securely in memory.
            - this has been used successfully for a java microservice to pull in configuration files and public certificates all referenced in memory.  This means there is no configuration footprint on the filesystem.
            -- switching from dev to QA in this setup simply means using a different token.

## Getting started
If you are a contributor, please have a look on the [getting started](GETTING_STARTED.MD) file. Here you can check the information required and other things before providing a useful contribution.

## Trusted Committers
- [Joel Rieke](mailto:joel_rieke@trimble.com)
- [David Mkrtychyan](mailto:david_mkrtychyan@trimble.com)
- [Karnveer Gill](mailto:karnveer_gill@trimble.com)
- [Meghan Bailey](mailto:meghan_bailey@trimble.com)

## Contributing
Contributions are always welcome, no matter how large or small. Before contributing, please read the [code of conduct](CODE_OF_CONDUCT.MD).

See [Contributing](CONTRIBUTING.MD).

## Code review
Check the [code review](CODE_REVIEW.MD) information to find out how a **Pull Request** is evaluated for this project and what other coding standards you should consider when you want to contribute.

## Current effort
Titrating.  Tierceron can do a lot of things.  Some features are very easy to set up and use, others not so much.  Contributions welcomed!
