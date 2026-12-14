# Windows prototype verification

## AI state I/O regression check · 2026-12-14

Windows amd64, Ryzen 5 9600X, Go 1.27.1. Synthetic time and a temporary
directory with 25,672 synthetic request keys. Initial creation is excluded.
The test advances the clock one second per sample. File identity checks and
a separate Windows GetProcessIoCounters run agreed on these results.

| Input | File replacements | Sync calls on successful writes | Process write bytes |
| --- | ---: | ---: | ---: |
| 600 unchanged samples | 0 | 0 | 0 |
| 600 changing quotas including final flush | 10 | 10 | 14,531,530 |
| One new token-bearing request | 1 | 1 | 1,453,234 |

Sync counts follow the single Sync per successful replacement in the writer.
These are logical writes in an isolated module test. Physical SSD traffic,
live subscription services and USB output were outside this measurement.
The adapter test separately drives ten normal rounds in each monitoring mode
and checks one worker per round, including delayed startup notifications.

| Heartbeat with 25,672 keys | Bytes allocated per operation | Allocations per operation |
| --- | ---: | ---: |
| Memory-only before, 5 iterations | 18,213,209 | 102,946 |
| Memory-only after, 5 iterations | 1,728 | 17 |
| File-backed after, 1,000 iterations | 3,992 | 30 |

Run the following checks from the repository root with Go on PATH.

```powershell
go test ./internal/aiadapters -run TestStartupUpdateDoesNotWakePoll -count=1
go test ./modules/aisubscriptions -run TestDiskWriteBudget -v -count=1
go test ./modules/aisubscriptions -run '^$' -bench BenchmarkObserveHeartbeat -benchmem -benchtime=5x
go test ./modules/aisubscriptions -run '^$' -bench BenchmarkDiskHeartbeat -benchmem -benchtime=1000x
```

## Original hardware checks

Date: 2026-09-17. Platform: Windows amd64, Go 1.27.1 (project-local archive SHA-256 checked against official release metadata).

## Hardware results

| Screen | Serial | Final static transaction | Bytes including initialization |
| --- | --- | --- | --- |
| Pump 1 | PUMP_SERIAL | 27 ms, matching opcode/timestamp replies | 28149 |
| Fan 2 | FAN_SERIAL_1 | 352 ms with final input-drain fix, reset59 and frame62 replies | 368704 |
| Fan 3 | FAN_SERIAL_2 | 249 ms, reset59 and frame62 replies | 368704 |
| Fan 4 | FAN_SERIAL_3 | 250 ms, reset59 and frame62 replies | 368704 |

These are single static initialization-plus-frame measurements, **not** sustained frame rates or a benchmark against the vendor application. The fan sequence includes a deliberate 200 ms reset delay. The final review fix adds a 100 ms idle receive boundary, hardware-tested on fan 2; fan 3/4 measurements precede that fix. Process startup is excluded.

The owner confirmed: **“All four look correct.”** This was after correcting fan orientation to landscape. The RGB stripes, white top stripe and distinct numbers were the calibration pattern. Vendor JONSBO was stopped to release the handles; no firmware or cooling settings were changed.

## Tests

The suite covers supported device filtering, explicit unambiguous selection, command fields and encryption envelopes, captured fan command/reply fixtures, frame numbering and boundaries, wrong-size rejection, image row/color conversion, aspect ratio/letterboxing, rotation, cancellation, short writes, missing replies, bounded empty reads and pump reply correlation. A separate review caught stale fan59/62 replies falsely confirming a new frame; its regression failed before the fix and passes with the bounded input drain. Follow-up review found no remaining concrete issue in that fix.

Run `scripts/build.ps1` to repeat tests, vet and build. Run `bin/jonsbo.exe list` for live enumeration. Hardware write tests are explicit CLI commands and are not part of `go test`.

## First-milestone scope

Delivered: serial-addressed CLI, static PNG/JPEG input, generated patterns, optional logical previews, configurable rotation, WinUSB discovery, bounded transactions, handle cleanup, protocol documentation and a Windows executable.

Not yet delivered: background service, reconnect worker, live sensors, animated content, visual layout editor, notification ingestion or AI-agent integrations. The CLI re-enumerates each invocation and has no frame queue. Long-running reliability and hot-unplug behavior still need physical testing when those features are implemented.

## Startup repair verification — 2026-10-08

The registered elevated sign-in task still launched an older installed 0.4.0
executable after a newer workspace build saved AI widgets. Its server repeatedly
exited with `json: unknown field "provider"`. The same failure was reproduced
with the old executable and a copied layout file. The current executable loaded
that copy successfully. The installed startup executables were updated, with
backups retained and no saved-layout edits.

The startup check also reproduced a quota ordering bug. OpenAI authentication
could finish more than one second after a poll began; a quota timestamp captured
at poll start was then rejected behind the newer account update. Quota and daily
usage observations now use the time their native read completes. A regression
with delayed native authentication and the real aggregation module failed before
the correction and passed afterward.

Verification used the existing elevated Windows startup task and its native
profile, rather than relying on the workspace process alone. All four physical
display workers reported live writes, both native subscription logins were
detected, both providers' quota readings were fresh, and the task's saved layout
file was unchanged. Normal monitoring was restored through the registered task.
The full Go suite, vet, all four executable builds, and 23 JavaScript tests passed.
An independent scoped review and test run found no concrete issue. This check
launched the sign-in task directly; it did not reboot the PC or publish a release.
