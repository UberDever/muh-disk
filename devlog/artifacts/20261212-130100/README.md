# Scaling checks for 0.3.36

Linux, temporary repositories, one run. The two replicas used loopback. The app build ran during part of the test. These measurements do not predict Android latency.

| Workload | Result |
| --- | --- |
| Root with 11,249 paths beneath one folder | Four reads took 0.17–0.43 ms. The third ran while the test held the checkout lock. ResumeCheckout queued no scan. |
| Stage directory enumeration for 11,249 tracked paths across 3,000 folders | 60 ms including grouping. The [earlier run](../20261212-122250/README.md) took 474 ms. |
| Repeated Stage of 11,249 small unchanged files | 323 ms, zero selections |
| One tracked 128 MiB ZIP | Names appeared in 0.38 ms. Five full status checks took 522 ms total. |
| 50,000 unchanged transfer rows | Comparison averaged 3.4 ms per poll. The old copy and sort averaged 51 ms. A changed list still needs a new snapshot. |
| 157 files, 200 MiB | All hashes matched. [Transfer test](bulk.txt) |

The [probes](probes.go.txt) adapt the original audit to the new interfaces. They warm the baseline through the same save function as the app, include the Stage grouping step and time both name delivery and complete status. The previous contention probe expected an unnecessary checkout, so this one holds the lock explicitly. The transfer probe measures reuse of unchanged rows. The full pack test deliberately supplies no common base. [Raw output](results.txt).

With Go and libgit2 configured as for the project tests, run from the repository root

```sh
d="$PWD/devlog/artifacts/20261212-130100"
overlay=$(mktemp)
printf '{"Replace":{"%s/internal/replica/audit36_test.go":"%s/probes.go.txt"}}' "$PWD" "$d" > "$overlay"
go test -overlay="$overlay" ./internal/replica -run '^TestAudit(35|Contention)$' -v -count=1
rm "$overlay"
MUH_BULK_TEST=1 go test -v -count=1 ./internal/replica -run '^(TestScale.*|TestSharedFolderBulkSync)$'
```

## Remaining costs

- A changed HEAD still requires an index walk to check removals. After restart the first changed checkout rebuilds its in-memory identities. A matching migrated checkpoint with local bookkeeping skips that work.
- Browse verifies file contents after listing. Stage and Submit retain separate checks. Large inline drafts still use review.json. The index of chunk locations uses memory proportional to chunk count.
- A transfer attempt reuses TLS within one file. A failed transfer restarts that file. A verified partial-resume format would need separate recovery and cleanup rules.
- The 128 MiB limit applies to each Git pack. First pairing and peers without a recognized shared revision can still require full history. A blob manifest is limited to 8 MiB, about 33 GiB of data. Repository paths are limited to 2,048 bytes.
