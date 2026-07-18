# Releasing terragrunt-action

This repository publishes **immutable, attested releases** to harden the CI/CD
supply chain. Once a release is published, its tag and assets are frozen and
cannot be moved, altered, or deleted — consumers can cryptographically verify
exactly what they run.

## Versioning

We follow [Semantic Versioning](https://semver.org): `vMAJOR.MINOR.PATCH`.

- **MAJOR** — breaking change to `action.yml` inputs/outputs or behavior.
- **MINOR** — backward-compatible new input/feature.
- **PATCH** — backward-compatible bug fix.

## Two-tier tag model

GitHub immutable releases permanently freeze a release's exact tag, but GitHub
Actions are conventionally consumed via a moving major tag. We reconcile these
with two kinds of tags:

| Tag             | Kind                         | Movable? | Has a GitHub Release? |
| --------------- | ---------------------------- | -------- | --------------------- |
| `v3.1.0` (etc.) | Immutable release            | No       | **Yes** (immutable)   |
| `v3`            | Floating major convenience   | Yes      | **No** — never        |

> ⚠️ **Never publish a GitHub Release on the `v3` major tag.** Doing so would
> make it immutable and permanently freeze the major pointer. The major tag must
> stay a plain git tag so it can be force-moved to each new `v3.x`.

Once a tag has been used for an immutable release it is permanently reserved —
it cannot be reused even after deletion. Pick exact version numbers carefully.

## Cutting a release

1. Ensure `main` is green (the [Test workflow](.github/workflows/test.yml) runs
   pre-commit + terratest on every push/PR).
2. Create and push the exact SemVer tag:
   ```bash
   git checkout main && git pull
   git tag v3.1.0
   git push origin v3.1.0
   ```
3. The [Release workflow](.github/workflows/release.yml) then automatically:
   - re-runs the tests as a gate,
   - publishes an **immutable** GitHub Release for `v3.1.0` (with a signed
     attestation, because immutable releases are enabled on the repo), and
   - force-moves the floating `v3` tag to the released commit.

## Consuming releases

Prefer pinning to the immutable exact version or its commit SHA; the moving
major tag is a convenience:

```yaml
# Most secure — immutable, verifiable:
uses: benjigill/terragrunt-action@v3.1.0
# Convenience — moves with the latest v3.x:
uses: benjigill/terragrunt-action@v3
```

Do **not** consume `@main` in production pipelines — it is mutable and defeats
the purpose of immutable releases.

## Verifying a release attestation

Immutable releases carry a signed attestation you can verify with the GitHub
CLI:

```bash
gh release view v3.1.0 --repo benjigill/terragrunt-action   # shows "Immutable"
gh attestation verify --repo benjigill/terragrunt-action <artifact-or-ref>
```
