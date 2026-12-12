# Scaling audit of muh disk 0.3.35

Reviewed c2eac33 on 12 December 2026. All changes below are proposals.

## Why Browse waits

The phone log shows 10,304 of 11,249 Git entries read after 35 seconds. That counter measures checkout. It does not time the folder request.

Foreground startup opens each attached repository. ResumeCheckout queues a checkout even when HEAD equals OLD_HEAD. Checkout holds the same treeMu lock that Browse needs, through the Git read and file checks. A tap near the end can wait several seconds. The ordinary folder query already limits Git reads to direct children. The Android UI ignores late results but the old Browse call can keep the lock after navigation.

I reproduced contention with 11,249 small tracked files under one root folder. After a completed checkout, I called ResumeCheckout with unchanged HEAD and waited for the lock. Root Browse took 157 ms, then 22 ms immediately after. Two earlier reads took 108 and 65 ms. Device storage and scheduling affect these times. To attribute the phone delay, log lock wait, Git read, baseline load, directory listing and hashing separately, with path count and bytes.

Sources in cmd/android/catalog.go and cmd/android/browse.go. See internal/replica/repo.go ResumeCheckout, transfer.go planLocked and worktree.go checkoutFiles, readSnapshot and Browse.

## Isolated measurements

One Linux run with temporary repositories. Allocations are cumulative Go heap allocations per operation. They exclude native libgit2 memory. Timings are illustrative. No Android or Wi-Fi throughput estimates.

| What changed | Measured cost |
| --- | --- |
| Empty Browse with 0, 11,249 or 100,000 synthetic checkout records | 0.13, 9.5 or 66.6 ms per read over ten reads. At 100,000 records each read allocated 21 MiB. |
| One tracked ZIP grew from 1 to 128 MiB | Five folder reads took 15 then 675 ms total. Sparse files isolate hashing with little storage I/O. |
| Same 11,249 Git paths spread over 10, 100, 1,000 or 3,000 folders | Stage directory enumeration alone took 6.6, 34, 171 or 474 ms. Git-only folders, no file hashing. |
| 1,000 openRegular calls at depth 1, 5, 20 or 50 | 16, 41, 403 or 2,706 ms. This measures the checked open helper. Stage already reuses a parent for siblings. |
| 1,000, 11,249 or 50,000 transfer jobs | Copy and path sort averaged 0.9, 10 or 51 ms and allocated 0.14, 3.6 or 16.3 MiB per snapshot before Android layout. |
| One inline path with 1 then 16 incompressible 1 MiB versions | Pack grew from 1 to 16 MiB. Building it took 64 ms then 3.21 s. Compressible text can behave differently. |

## Fix order

1. **Avoid redundant checkout.** Reuse the pending-check logic in transfer.go on foreground open. Keep recovery for migration, missing state, pending restores, cancelled jobs and interrupted commits. Test those paths before skipping work. An equal-HEAD peer sync already has a fast path. For a changed HEAD, reconcile changed paths and unfinished work. A one-note change now triggers diskID on every resident blob because reconcileBlob gates its shortcut on checkpoint equality. The existing gitdb.Changed skips deletions. Include deleted paths and partial checkout state explicitly. Test A → interrupted B → C where C restores A.
2. **Stop decoding checkout.json for one path.** Both localSnapshotLocked and receiveShared decode the entire baseline. Receiving M files against N existing records can parse M × N records, plus retries. Use an immutable per-repository snapshot with a single publication point after durable writes. Batch missing-file Restore updates in Submit, which now rewrites the map inside a loop. Keep destination checks before installation.
3. **Show names first.** Browse reads direct Git bodies, hashes tracked working files before returning and stats rows again for modification times. Show a checking state, verify visible rows first and cancel obsolete work. Use short locks and reject stale results by revision. Reuse checked directory handles for siblings. Keep path confinement, symlink rejection and Submit hash checks. Report paths beyond the 2,048-byte safePath limit. Directory enumeration currently skips them.
4. **Index paths once for Stage.** SelectAllContext calls directoryItems per folder. Each call scans all tracked paths and drafts. Group them by parent once, including Git-only folders. This affects repeat staging. A new repository with no Git entries or drafts avoids this multiplier. SelectFiles also clones all pending choices per tap. Test thousands of individual edits as well as Stage all.
5. **Bound memory and UI work.** EntriesProgress materializes every Git body, including inline notes. Submit, commit, checkout, import validation and GC can each read a full tree. Commit checks every path's ancestors and then queues checkout. Use path and object IDs for structural checks, load bodies on demand and stream full audits. Submitted inline data also expands by about a third in review.json through base64. In transfer.go two active slots still allow one waiting goroutine and peer slice per job. Use a bounded queue. Cache transfer snapshots by revision and sort once. Android review.go currently sorts again and builds rows for every job.
6. **Reduce transfer overhead.** A cold 1 GiB blob needs a manifest and 4,096 sequential 256 KiB block requests with one successful peer. peer.go exchange creates a fresh TLS connection per request. Reuse connections scoped to the pinned peer and Wi-Fi network lifetime. Avoid retrying an unreachable peer for each block. A failed shared transfer discards its temporary file and starts over. Test interruption near completion and at a scheduled window boundary. Consider verified partial resume separately. Repeated identical chunks can cause quadratic offset copying because blockIndex.lookup copies every location for each request. Try one verified location first and fall back on failure.
7. **Limit maintenance work.** archive.go reloads HEAD for each commit batch of 64 files or 15 seconds. Validate exact batch paths against the current head. Keep destination verification and local residence checks. GC needs a complete reachability check. Stream the scan and retain safeguards for pending additions. Startup also loads blob locators and indexes every chunk. Measure memory across all attached repositories, especially with duplicate content.

## Limits that can stop sync

- **128 MiB Git pack.** db.c md_pack walks reachable history. db.go Pack checks the size only after building the buffer. A small current tree can exceed the limit through old inline revisions. The client also has a 90-second request timeout. Prioritize common-base negotiation and bounded streaming before repositories hit the cap. Support first pairing with no shared history. Increasing the cap alone increases memory pressure.
- **8 MiB blob manifest.** files.go emits 59-character CIDs. With JSON delimiters the limit is 135,300 chunks, about 33 GiB per file. Reject oversized files before hashing the whole input. Larger files need a new manifest scheme.

## Repeat the probes

Use the project's Linux Go and libgit2 build environment at the reviewed revision. From the repository root run

```sh
d="$PWD/devlog/artifacts/20261212-122250"
overlay=$(mktemp)
printf '{"Replace":{"%s/internal/replica/audit35_test.go":"%s/probes.go.txt"}}' "$PWD" "$d" > "$overlay"
go test -overlay="$overlay" ./internal/replica -run '^TestAudit(35|Contention)$' -v -count=1
rm "$overlay"
```

[Probe source](probes.go.txt) and [raw output](results.txt). The four root reads are two initial reads, one during resumed checkout and one afterward.
