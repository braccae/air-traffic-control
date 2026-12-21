# Container images (`container/podman`)

The `container/podman` plugin's `Read` payload gained a read-only image
inventory next to the container and pod lists. It answers "which images exist
on this host, which ones does a container still use, and how much could
removing the unused ones free". The `Read` path mutates nothing: no image is
pulled or tagged by it. A separate, explicitly confirmed action can remove the
images a prune plan names (see [Executing a prune](#executing-a-prune)).

## What is collected

For every Podman image store reachable on the host:

- the rootful store (`/run/podman/podman.sock`, or the escalated
  `podman images --format json` CLI fallback), and
- every unprivileged user store discovered by `ProbeUnprivilegedUsers`
  (`/run/user/<uid>/podman/podman.sock`, with the same `su` and direct
  `XDG_RUNTIME_DIR` CLI fallbacks used for containers).

Each image row is normalized to:

| Field | Meaning |
| --- | --- |
| `id` | Full image ID (`Id`, `ID` or `id` from Podman JSON) |
| `repoTags` | Repository tags, from `RepoTags`, `Names` or `Repository`+`Tag`; omitted when there are none |
| `repoDigests` | Repository digests (`registry/repository@sha256:...`), omitted when there are none |
| `digest` | Bare image digest, omitted when empty |
| `registry` | Registry host derived from the first repo digest or tag, omitted when unknown |
| `size` | Image size in bytes (JSON number or numeric string) |
| `dangling` | `true` when the image has no repository tags |
| `user`, `uid`, `rootless` | Owning store identity |

Rows without an ID are skipped instead of failing the whole store, and a
failing user store is skipped. A store that cannot be read leaves the image
list empty; image collection errors never fail the plugin `Read`.

## Provenance

Each row also records where the image came from, entirely from local JSON:

- **Names fallback.** The Libpod socket API emits `RepoTags`, while
  `podman images --format json` on the CLI path emits `Names` (and no
  `RepoTags`); a `Repository`+`Tag` pair is accepted when both are present.
  Every source is trimmed, deduplicated in first-seen order and `<none>`
  entries are dropped, so an image known only through `Names` is no longer
  marked dangling.
- **Repo digests and digest are display-only.** `repoDigests` keeps the
  `registry/repository@sha256:...` references in order and `digest` keeps the
  bare digest. The UI shows them; they are never used to pull, verify or prune
  anything.
- **The registry is derived locally.** `registry` is the host part of the first
  repo digest, else of the first tag (`RegistryFromReference`): a reference
  without a slash is a repository on `docker.io`, `index.docker.io` is
  normalized to `docker.io`, and `localhost`, a dotted host or a host with a
  port is kept as-is (lowercased). The bare `digest` field is never used for
  this because `sha256:...` carries no repository.
- **No registry is ever contacted.** Deriving provenance is pure string
  parsing: no registry login, API call or manifest lookup happens here.

`Read` returns `images` (all stores), `imageUsages` (one entry per image) and
`imageSummary` (`total`, `inUse`, `unused`, `dangling`, `totalBytes`,
`reclaimableBytes`).

## Matching rules

`ClassifyImages(images, containers)` decides whether a container references an
image:

- **Same store only.** A container can only use an image from its own store:
  rootless flag, user and UID must all be equal. A rootless container whose
  image tag is identical to a rootful image does not mark that rootful image as
  used, and two users never share usage.
- **Reference forms.** A container references an image when its `Image` value
  equals one of the image's repository tags, the full image ID, the 12
  character short ID, or a normalized tag. Normalization strips a leading
  `docker.io/` and then `library/`, so `alpine:3.20`,
  `library/alpine:3.20` and `docker.io/library/alpine:3.20` are the same tag.
  Empty tags never match.
- `usedBy` lists the container names that reference the image, sorted and
  deduplicated, so two containers on one image produce a single entry with
  both names.

Entries are ordered by size descending, then image ID ascending, so repeated
collections are stable.

## Reclaimable bytes is an upper bound

`reclaimableBytes` is the sum of the sizes of all unused images. It is an
**upper bound**, not a promise: image layers are shared between images, and an
unused image can still share layers with a used one, so actually removing
everything unused frees less than the number suggests. `dangling` images (no
tags) are usually the safest part of that estimate.

## In the UI

The image inventory renders in the node's Podman container manager, between
the standalone containers and the Docker engine view (Podman mode only):
`src/components/PodmanImagesSection.tsx` consumes the plugin `Read` payload
through the tolerant parsers in `src/utils/podmanImages.ts`.

- Images are grouped per owning store (user, UID, rootless flag) with the same
  security badge used for containers, and each row shows the tag (`<none>` when
  dangling), the short ID, size, `In use` / `Unused`, the containers using it
  and the store user.
- The summary chips (total, in use, unused, dangling, total size,
  reclaimable) come from the plugin's `imageSummary`; nothing is recomputed or
  invented in the browser.
- A registry summary chip line groups the images by registry (count and bytes),
  each row has a `Registry` column (`unknown` when no reference yields one),
  and the image cell shows the short digest with the full value in its title.
- **Reclaimable is an upper bound**, labelled as such in the chip, for the
  layer-sharing reason above.
- The inventory itself has no pull or tag action: the only mutation is the
  confirmed prune of the plan card (below), and a failed image read shows an
  error without hiding the container list.

## Layer history

Next to the inventory, `Read` returns `imageLayers`: a map from full image ID
to that image's history entries (`id`, `created`, `createdBy`, `size`,
`comment`).

- **What is collected.** For each image, the Libpod endpoint
  `/v4.0.0/libpod/images/<id>/history`, falling back to
  `podman image history <id> --format json`. Rootful images use the rootful
  store; rootless images use their owning user store with the same `su` and
  `XDG_RUNTIME_DIR` fallbacks as the image list.
- **Ten-largest cap.** History commands are expensive, so only the 10 largest
  images (size descending, then ID ascending) are queried. A host with 30
  images runs at most 10 history commands.
- **Failures are skipped.** A failing or empty history produces no entry for
  that image and never fails `Read`; the rest of the payload is unaffected.
- **Sizes are history sizes.** Each entry's size is what Podman reports for
  that history step, not a reclaim estimate: layers are shared between images,
  so summing them is not the space a prune would free.
- **Layer browsing is read-only.** No image is removed, pruned, pulled or
  tagged from the layer card; pruning happens only through the confirmed plan
  action below.

## Prune planning

Next to the inventory, `Read` returns `imagePrunePlan`: an exact, read-only
description of what a conservative prune policy would remove on this host.

- **Policy `dangling-only`.** A candidate must be dangling (no repository
  tags) *and* not referenced by any container of its own store. A tagged image
  is never a candidate, even when unused: a tag is a name a user can depend on.
  A dangling image that a container (running or stopped) still references is
  never a candidate either, and an image from another user's store is never
  matched by a shared ID. This is deliberately narrower than
  `reclaimableBytes`, which counts every unused image.
- **The plan.** `candidates` (the images the policy would remove, ordered by
  size descending, then ID, then store identity), `candidateBytes` (their
  summed sizes), `inUseSkipped` (dangling but referenced by a container) and
  `taggedSkipped` (unused but tagged). `candidates` is `[]`, never null.
- **The plan hash.** `planHash` is the first 16 lowercase hex characters of
  `sha256` over the candidate lines
  `<rootless>|<user>|<uid>|<id>|<size>`, sorted and joined with newlines. A
  future approval-gated removal action must echo it back so the plan the user
  saw is the plan being confirmed. It is **not a secret and does not
  authenticate anything**: anyone can recompute it from the same plan, so it
  proves agreement, not identity or permission.
- **The plan removes nothing by itself.** The plan card's prune button only
  opens a confirmation; no removal runs until it is confirmed.

An owner who prefers the shell can still prune manually on the host:

```bash
podman image prune      # only dangling images (the dangling-only policy)
podman image prune -a   # every image no container uses - also drops tagged images
```

`-a` is wider than this plan: it removes tagged images too, so they would have
to be pulled again. Prefer the plain `podman image prune` unless you really
mean it.

## Executing a prune

The plan card has a danger-styled **Prune images** button, disabled when the
plan has no candidates. It opens a confirmation that shows the candidate
count, the total bytes and the full plan hash, and states that the listed
images are removed permanently while tagged images are never touched. Nothing
runs before the confirm button: there is no auto-prune, no schedule and no
background job.

On confirm the browser POSTs `{host, planHash}` to `POST /api/podman/prune`:

- **Hash echo.** The daemon re-reads every image store and container, rebuilds
  the plan and compares its hash with the one confirmed. A mismatch (or a
  malformed hash) is refused with `409` and the *current* hash, and no command
  runs: the UI shows "prune plan changed since preview" so the operator
  reviews the fresh plan.
- **Per-image removal, no force.** Each planned image is removed with
  `podman rmi <id>` only, through the escalation chain `run0` -> `sudo -n` ->
  `doas -n` -> direct (the owning user's chain for rootless stores). There is
  no `--force`, so an image a container started using meanwhile survives and
  is reported as failed instead.
- **Exactly the plan.** Removal is per image ID from the confirmed plan, never
  `podman image prune -a`: tagged images are never candidates and are never
  removed.
- **Failures are reported, not fatal.** One refused image does not stop the
  rest; the response report lists `removed`, `failed` and the `freedBytes`
  actually booked.
- **Owner-gated.** This action is gated for the owner in this loop: no
  automatic prune ever runs, and the PR that adds it is classified High Risk.

## Not implemented yet

Registry browsing (searching, inspecting and pulling from a registry) is not
implemented. There is also no scheduled or automatic prune, and `podman image
prune -a` is deliberately not offered: the only removal is the confirmed,
per-ID execution of the dangling-only plan.
