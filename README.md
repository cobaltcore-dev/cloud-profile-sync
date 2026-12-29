<!--
SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company

SPDX-License-Identifier: Apache-2.0
-->

# cloud-profile-sync

## About this project

Automatically updates properties of a [Gardener](https://github.com/gardener/gardener) `CloudProfile`, e.g. `machineImages` based on various sources, such as tags in an OCI repository.

## Requirements and Setup

- a recent `go` compiler
- GNU `make`
- `docker` to build the container

The tests can be run with `make check`.

## Usage

Initially, apply the `ManagedCloudProfile` CRD to your virtual garden apiserver.
Then a `ManagedCloudProfile` can be created:
```yaml
apiVersion: cloudprofilesync.cobaltcore.dev/v1alpha1
kind: ManagedCloudProfile
metadata:
  name: cloud-profile-name
spec:
  cloudProfile:
    # regular CloudProfile spec, but some fields are optional
    # to enable fully automatic management
  machineImageUpdates: # configures automatic management of machineImages
  - imageName: gardenlinux
    provider: # provider updates the providerConfig about images
      ironcoreMetal: # updates gardener-extension-ironcore-metal
        registry: docker.io # hostname of registry to pull the image from
        repository: gardenlinux/gardenlinux  # repository to pull the image from
    source: # source used to check for image
      oci: # OCI registry source
        registry: docker.io # hostname of registry
        repository: gardenlinux/gardenlinux # repository to watch
        insecure: false # disables HTTP
        username: "" # username for basic auth
        password: "" # reference to a secret to lookup a password for basic auth
          name: ""
          namespace: ""
          key: ""
    config: # optional, restricts which source versions enter the CloudProfile
      # blockedVersions excludes exact semantic versions even if present in the source.
      blockedVersions:
      - "2428.0.0"
      # allowedVersionPatterns, when non-empty, keeps only versions that match at
      # least one entry (entries are ORed). An entry is one or more terms separated
      # by a space, and a version must match every term (terms are ANDed).
      # A term is a glob or a bound. In a glob "*" matches any value at that
      # semantic version component and omitted trailing components default to "*"
      # ("2150.*" means major 2150, any minor/patch). A bound is ">=" (inclusive
      # lower bound) or "<" (exclusive upper bound) followed by a complete
      # major.minor.patch version, with no wildcards.
      allowedVersionPatterns:
      - ">=2150.14.0 <2200.0.0" # from 2150.14.0 up to, but not including, 2200.0.0
      - ">=2262.0.0 2262.*"     # OR 2262.x from 2262.0.0 on
      classification: # optional, tunes the lifecycle of the versions
        # stabilizationPeriod withholds versions published less than this long ago
        # (unless a Shoot already references them). Default: disabled.
        stabilizationPeriod: 168h
        # maxSupportedAge is how long a version stays usable. Default: 4320h (6 months).
        maxSupportedAge: 4320h
  garbageCollection: # optional, age-based garbage collection of stale versions (OCI only)
    enabled: true
    maxAge: 168h
```

Every version written into the CloudProfile gets a lifecycle, computed from the
time it was published (the registry push time for OCI sources, the image creation
time for Glance) on every reconcile:

```
expirationDate = publishedAt + stabilizationPeriod + maxSupportedAge
```

Because it depends only on the publish time, the date is the same on every
reconcile. Versions are grouped by their major version (for GardenLinux a date,
such as `1877` or `2150`). Within a major, only the latest version (highest
minor, then highest patch) is `supported`; all older versions are `deprecated`. Both keep their
`expirationDate`, so Shoots are migrated when it passes and not before.

Once the `expirationDate` has passed, the version is removed from the
CloudProfile. If a Shoot still references it, it is kept as `deprecated` with the
past `expirationDate`, which Gardener treats as expired, and is removed once no
Shoot uses it any more. (`expired` itself cannot be set as a classification
unless Gardener's `VersionClassificationLifecycle` feature gate is on, which is
why the classification stays `deprecated`.)

A version excluded by `config` (blocked, or not matching a non-empty
`allowedVersionPatterns`) is removed from the CloudProfile. If a Shoot still
references it, it is kept instead, marked `deprecated` with `expirationDate` set
to the time of the reconcile that first excluded it, so Gardener treats it as
expired and force-migrates the Shoots at their next maintenance window. Later
reconciles keep that first date.

For OCI sources, `config` is also applied to the registry tags *before* their
manifests are fetched, so tags that would be excluded are never pulled. A tag is
judged by its semantic version prefix (for example `2254.0.0` for the tag
`2254.0.0-baremetal-sci-usi-amd64`). Tags that are not valid semver, and tags
referenced by a Shoot, are always fetched; the exclusion rules above are then
applied to the fetched images as usual.

If `config` removes every version for an image (for example, blocking the only
supported version, or an allowlist that matches nothing), the image is left
without versions and Gardener rejects the CloudProfile, which is reported in the
status of the `ManagedCloudProfile`.

Reconciliation takes care of creating the respective `CloudProfile`.

## Support, Feedback, Contributing

This project is open to feature requests/suggestions, bug reports etc. via [GitHub issues](https://github.com/cobaltcore-dev/cloud-profile-sync/issues).
Contribution and feedback are encouraged and always welcome.
For more information about how to contribute, the project structure, as well as additional contribution information, see our [Contribution Guidelines](CONTRIBUTING.md).

## Security / Disclosure

If you find any bug that may be a security problem, please follow our instructions at [in our security policy](https://github.com/cobaltcore-dev/cloud-profile-sync/security/policy) on how to report it.
Please do not create GitHub issues for security-related doubts or problems.

## Code of Conduct

We as members, contributors, and leaders pledge to make participation in our community a harassment-free experience for everyone.
By participating in this project, you agree to abide by its [Code of Conduct](https://github.com/SAP/.github/blob/main/CODE_OF_CONDUCT.md) at all times.

## Licensing

Copyright 2025 SAP SE or an SAP affiliate company and <your-project> contributors.
Please see our [LICENSE](LICENSE) for copyright and license information.
Detailed information including third-party components and their licensing/copyright information is available [via the REUSE tool](https://api.reuse.software/info/github.com/cobaltcore-dev/cloud-profile-sync).
