# Release signing

## Image publishing

`Docker Image` calls the existing CI and Security Scan workflows for the same
commit. Both must pass before a `main` push or manual run on `main` can publish
`latest`, `main` and `sha-<short-commit>` to GHCR. Pull requests targeting `main`
only build an image locally on the runner. Other branches run CI and security
checks without publishing. No VPS credentials or release signing key are needed.

The separate `Release` workflow only publishes versioned GHCR tags. It does not
replace `latest`, including when `SIMPLE_RELEASE` is enabled.

## Signed binary release

Run the `Release` workflow on `main` without inputs. It reads the default version from
`backend/cmd/server/VERSION`, creates that tag when unused, or increments the patch
number until it finds an unused tag. The GitHub Release body is intentionally empty
and can be edited after publishing.

Binary releases from this repository are authenticated with an Ed25519 signature over
`checksums.txt`. The updater and installer reject a release when `checksums.txt`,
`checksums.txt.sig`, or the signature verification is missing or invalid.

The public key is committed in:

- `deploy/update-signing-public-key.txt` for the Go updater and release workflow.
- `deploy/update-signing-public-key.pem` for the installation script.

Forks inherit the upstream public key, not the private key. Before enabling
signed binary releases, provision a separate signing identity and update both
public key files and `UpdateSigningPublicKey` in
`backend/internal/application/update/update_service.go` together. Previously
installed binaries must receive the new trust anchor through a trusted deployment.
Store the matching private key only in the fork's GitHub Actions secret
`UPDATE_SIGNING_PRIVATE_KEY`, for example from an ignored local file:

```bash
gh secret set UPDATE_SIGNING_PRIVATE_KEY --repo ling-drag0n/sub2api-no2api-lin < .release-secrets/update-signing-key.pem
```

Back up the private key in an approved secret manager before removing the local copy.
Do not commit the private key or paste it into workflow files, issues, or logs. The
release workflow fails closed when the secret is absent or does not match the committed
public key.
