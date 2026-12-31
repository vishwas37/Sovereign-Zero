# Sovereign Zero operator guide

For **Phase 6**, use the [distributed testnet guide](distributed.md) to set up independent operators and automatic coordination.

[Project overview](../README.md) · [Wallet commands](#wallet-commands) · [Keys](#key-management) · [Migration](#migrate-an-existing-chain) · [Troubleshooting](#troubleshooting) · [Tests](#reproduce-the-tests)

Use Linux, [Go 1.27 or newer](https://go.dev/dl/) and a private local filesystem that supports hard links, file locking, atomic rename and directory sync. Run commands from the repository root. Python 3.9+ runs the process tests. The first build downloads the modules pinned in [go.mod](../go.mod).

| Choose | Default home | Use it for |
| --- | --- | --- |
| [`sznet`](../cmd/sznet/main.go) | `.sznet/` | A four-voter network with a separate wallet client and observer |
| [`sz`](../cmd/sz/main.go) | `.sovereign-zero/` | A single-producer chain with no network |

The two modes have independent genesis records, addresses and balances. Pass `-home DIR` before the command to select a different home. Use the same home consistently. For an older chain, [migrate](#migrate-an-existing-chain) before using the new binaries.

## Choose a consensus mode

Use the [Phase 5 guide](bft.md) for a new BFT network, certified histories and offline verification. The setup below creates the original Raft network. Keep the homes separate. The two networks have different chain identities and cannot spend each other’s balances.

## Start four voters

Build and initialise once. The directory must be new.

```sh
go build -o sznet ./cmd/sznet
./sznet init
```

Enter a long, unique passphrase at the hidden prompt and confirm it. In this local lab, the initial passphrase unlocks each role. You will need it at startup and for subsequent client commands.

Open four terminals in the same directory. Run **one command per terminal** and leave each process running. The default addresses are `127.0.0.1` on ports 18701 through 18704.

```sh
./sznet run 1
./sznet run 2
./sznet run 3
./sznet run 4
```

Use a fifth terminal to check that the voters agree on a nonzero leader ID.

```sh
./sznet status
./sznet -observer verify
```

A node reports its current leader, election term, committed payment height and tip hash. A new election can increase the term without adding a payment. A signed status reply is one voter’s view and can lag the majority.

**Try failover.** Stop the elected leader with Ctrl+C. Once the other three agree on a new leader, send a payment. Restart the old leader with its original `run` command and wait for the tip hashes to match. Run `./sznet verify` to replay all four histories. Stop each voter with Ctrl+C when finished. Use `run` to resume later.

## Block explorer

From the same directory as the binary, choose one command. Stop it with Ctrl+C. An optional port follows the command, for example `./sznet explore 9090`.

| Command | Input | Behaviour |
| --- | --- | --- |
| `./sznet explore-demo` | Embedded summary from a disposable network | No credentials or voter connections. The recording stays fixed. |
| `./sznet explore` | The observer in the default home | Prompts for the observer passphrase. Reads live voter reports. |
| `./sznet -home /path/to/observer-home explore` | Only `network.json` and `observer/` in that directory | Same live view, with no wallet or voter files on the explorer host. |

Visit `http://127.0.0.1:8787/` in a browser on the same computer. Keep the terminal open. In a separate terminal with the wallet home, run `./sznet pay alice bob 25` on a fresh network. Once the voters agree, open block 1 and follow the recipient to see Bob’s 25 SVRZ. Search accepts a height (including 0 for genesis), a full identifier or a unique prefix with at least six hex digits. Addresses start with `sz1`.

The observer challenges all four voters over authenticated TLS. Each polling cycle waits three seconds after the previous cycle. Three matching signed reports for the same chain, height and tip qualify a candidate. For a changed tip the observer replays the history from one matching voter, checking signatures, payments, hash links and the final tip. It can retry another matching voter within a 20-second cycle budget. An unchanged history is reused after fresh agreement. In BFT mode the observer also verifies the three commit votes on every block. The Raft leader label requires three reports agreeing on the term and leader, including the leader itself.

- **Stale data.** On disagreement or failed verification, the last verified history stays visible with a warning. Voter rows show the most recent poll. Until the first successful check, the explorer displays no ledger. A network error in the browser leaves the previous view visible with a warning.
- **Trust boundary.** In Raft mode the reports assume crash faults. In BFT mode the three-report display rule is separate from certificate verification. The explorer rejects a rollback or conflicting extension relative to its in-memory tip. Restarting clears that memory. Retain an independent checkpoint for recovery.
- **Privacy.** The browser receives a read-only projection at `GET /snapshot.json`. It contains addresses, amounts, block metadata and voter summaries. The observer credentials stay in Go. The HTTP listener binds only to IPv4 loopback and has no login. Other local processes and users can read the summaries. Do not forward the port or expose it through a proxy.
- **Scope.** A transfer ID is the explorer’s SHA3-384 fingerprint of the canonical signed transfer JSON, independent of the enclosing block hash. Accounts include the treasury and addresses in committed payments. The browser derives balances from the summary. The recording omits signatures and cannot independently verify a ledger. Use `./sznet -observer verify` for a complete comparison of all four live histories.

## Wallet commands

Try the following on a fresh running network.

```sh
./sznet new carol
./sznet address carol
./sznet pay alice carol 5
./sznet balance carol
```

A recipient can be a local wallet name or a full `sz1` address. Verify a full address with its owner. A well-formed string alone cannot prove control of a private key.

### Sign now and submit later

```sh
umask 077
./sznet sign carol bob 2 > gift.signed.json
./sznet submit < gift.signed.json
./sznet balance carol
./sznet balance bob
```

Signing queries the network and creates a payment without changing a balance. Submission sends those exact bytes. Carol should now have 3 SVRZ and Bob 2. A second submission fails because Carol’s nonce has advanced. Keep pending payments private. Anyone with the file and wallet-client access could submit one while its nonce remains current.

The signing format uses the ordered Go structs in [chain.go](../ledger/chain.go) and [network.go](../ledger/network.go), compact JSON, integer amounts and padded Base64 for binary fields. A signed payment on standard input must have one trailing LF. Avoid hand-editing or reformatting it.

### Read-only verification

```sh
./sznet -observer status
./sznet -observer verify
```

The observer has a dedicated transport key. It can read committed blocks and signed status reports without wallet seeds. Its credential does not authorise payment submission or voter messages.

## Key management

Protect the entire `keys/` directory for each role. The encrypted master key in `unlock.szk` is needed alongside the encrypted seed files. Keep backups and passphrases separately. There is no password reset or escrow.

Before separating the hosts, assign a unique passphrase to each voter, the wallet and the observer. These commands prompt for the current and replacement passphrases.

```sh
./sznet passwd 1
./sznet passwd 2
./sznet passwd 3
./sznet passwd 4
./sznet passwd client
./sznet passwd observer
```

The single-producer equivalent is `./sz passwd`. Both programs accept one line of 12–1,024 bytes. They read from the terminal so standard input remains available for payment data.

For automation, put the passphrase in a private regular file outside the repository and key directory. Restrict it to mode `0400` or `0600`. The flags take **paths**, never the passphrases themselves.

```sh
./sznet -pass-file /private/client.pass status
./sznet -pass-file /private/client.pass -new-pass-file /private/next.pass passwd client
```

A passphrase change rewraps the same master key. Old envelope backups still work with the old passphrase. Rewrapping cannot revoke copied secrets or remove keys from running processes. Use a fresh lab if any key may have been exposed.

## Private network layout

For an isolated LAN, supply four distinct private IPv4 endpoints in voter order when creating a **new** network. Replace these example addresses with those on your hosts.

```sh
./sznet init 10.42.0.11:18701 10.42.0.12:18701 10.42.0.13:18701 10.42.0.14:18701
```

Set separate passphrases, then distribute only the following files over a trusted channel. Install the same binary on every host. Check the digest of `network.json` against the trusted original through an independent channel. The manifest fixes the genesis and pins all six TLS certificates.

| Host | Files under its network home |
| --- | --- |
| Voter N | `network.json` and its own `node-N/` including encrypted keys and Raft state |
| Wallet | `network.json` and `client/` |
| Observer | `network.json` and `observer/` |

Restrict network access to these hosts. The certificates are valid for one year from generation. The lab has no automatic renewal or revocation service. Plan a fresh lab before expiry. Testing used four processes on a single Linux machine.

## Migrate an existing chain

> [!WARNING]
> Record a trusted tip with the previous binary after all payments settle. Stop **all** writers and back up the original directories. Never start old and migrated voters together. The original plaintext files remain on disk after migration.

### Four-voter network

Assemble one trusted, offline copy of the Phase 2 home with `network.json`, `client/` and the four current `node-N/` directories. The destination must be new.

```sh
go build -o sznet ./cmd/sznet
./sznet -home .sznet migrate .sznet-secure
```

The [importer](../internal/cluster/migrate.go) checks each voter’s identity, replays committed entries, preserves its term, vote and log, and creates new transport credentials. Start each voter with the new home, substituting 1 through 4 in separate terminals.

```sh
./sznet -home .sznet-secure run 1
```

Once replication settles, compare the reported tips with the checkpoint you recorded before migration.

```sh
./sznet -home .sznet-secure verify
```

### Local chain

```sh
go build -o sz ./cmd/sz
./sz -home .sovereign-zero migrate .sovereign-zero-secure
./sz -home .sovereign-zero-secure verify
```

Use the new home for every subsequent command. If a migration stops midway, retry with a fresh destination. Protect the original plaintext files and backups. The migration cannot undo previous exposure.

## Single-producer mode

Run a disposable three-block example with `go run ./cmd/sz demo`. To keep a local chain, run the following instead.

```sh
go build -trimpath -o sz ./cmd/sz
./sz init
./sz pay alice bob 250
./sz sign bob alice 40 > return.signed.json
./sz submit < return.signed.json
./sz balance alice
./sz balance bob
./sz block 1
./sz status
./sz verify
```

The producer signs each block. Every block after genesis contains one signed payment. The local store publishes each synced record at an unused height. A second writer cannot overwrite that height. Replay validates every record before deriving balances.

Use `./sz new carol` and `./sz address carol` to create and inspect another wallet. A verifier needs only the public `blocks/` directory to replay history. Save a trusted tip separately and use `./sz verify EXPECTED_TIP` to compare the exact snapshot. Without that reference, a valid shorter prefix or a different genesis can pass an ordinary replay.

## Troubleshooting

| Symptom | Next step |
| --- | --- |
| `leader=0` | Wait for an election. Check that at least three voters can reach each other. |
| No confirmation after a payment | Check the ledger and balances before retrying. A previously unacknowledged proposal can commit when quorum returns. |
| Tips differ or a voter is unavailable | Allow time for catch-up and restore any missing voter. Full verification needs all four online. |
| Voter directory locked | Locate the running process. Never duplicate an active voter or delete its state to restart it. |
| TLS identity error | Check the home, certificate validity, host clock and trusted manifest. Keep verification enabled. |
| Missing encrypted keys | Check the directory and envelope. Use the offline importer for a legacy plaintext home. |

The [Raft store](../internal/cluster/state.go) rewrites a checksummed image on durable changes. Checksums detect accidental damage but cannot prove freshness. Never restore an old voter image into a running network. There is no log compaction, and clients replay history, so keep experiments short.

## Reproduce the tests

The race detector requires a C toolchain on Linux. The [workflow](../.github/workflows/check.yml) also checks formatting and dependency integrity.

```sh
go mod verify
go vet ./...
go test -race -count=1 ./...
sh scripts/check.sh
go build -race -o sznet ./cmd/sznet
python3 scripts/network.py ./sznet
python3 -B scripts/bft.py ./sznet
```

For the [migration test](../scripts/migration.py), use a checkout containing the pinned Phase 2 commit. The script builds both sets of binaries, creates disposable ledgers and compares the pre- and post-migration results.

```sh
old=$(mktemp -d)
git archive 730d0cd170f1eab39f288a0c2e39e6d2cc592a2f | tar -x -C "$old"
python3 -B scripts/migration.py "$old"
```

[Return to the project overview](../README.md)
