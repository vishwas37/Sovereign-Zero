# Sovereign Zero

**Phase 3 · Encrypted keys · Mutual TLS 1.3 · Four Raft voters · ML-DSA-87**

Run four independent Go processes, send a signed payment and watch the network elect a new leader after a crash. Every node keeps its own signing key, durable votes and copy of the ledger. The wallet runs separately. All four start from the same genesis allocation of 1,000,000 test SVRZ to Alice.

> [!WARNING]
> Use disposable keys and valueless test units only. This is an unaudited experiment. Keys are encrypted at rest and traffic is encrypted in transit. Ledger history, balances, the public configuration and Raft logs remain readable on disk. Keep this lab on loopback or an isolated private network.

## Run the four-node demo

On Linux with [Go 1.27 or newer](https://go.dev/dl/) and Python 3.9+, run this from the repository root.

```sh
python3 scripts/network.py
```

The script uses a disposable passphrase, builds the real node binary, allocates four loopback ports and splits the keys and state into separate directories. It sends payments, kills the leader, verifies recovery and takes two voters offline. It then restarts all four, races two payments with the same nonce and brings a lagging voter back after eight more blocks. Success means all four chains replay to the same hash at height 12. The script removes its temporary network when it finishes.

## Keep a network running

For existing data, follow [migration](#migrate-a-stopped-chain). For a new network, build once and initialise a fresh directory. Use a private Linux filesystem with reliable file locks, rename and fsync.

```sh
go build -o sznet ./cmd/sznet
./sznet init
```

Choose a long unique passphrase at the hidden prompt. The same initial passphrase opens every role in this local lab. Each process asks for it when it starts. Losing the passphrase or the key envelope can make the keys unrecoverable.

Run one command per terminal in the same working directory. Each process listens on its own TCP port from 18701 through 18704.

```sh
./sznet run 1
./sznet run 2
./sznet run 3
./sznet run 4
```

After a few seconds, use a fifth terminal. The leader ID can change. A zero means the responding voter currently knows no leader.

```sh
./sznet status
./sznet pay alice bob 250
./sznet pay bob alice 40
./sznet balance alice
./sznet balance bob
./sznet verify
```

Expect Alice to hold 999,790 SVRZ and Bob 210. If verification catches a follower in the middle of replication, rerun it after the network settles. Stop the reported leader with Ctrl+C, wait for a new election and send another transfer. Restart the stopped process with its original run command to catch up. Never run init again on an existing network.

| Command | What it does |
| --- | --- |
| `./sznet status` | Challenge each voter for a signed report of its term, leader, committed ledger height and tip |
| `./sznet verify` | Replay each voter’s public history against its signed tip and require all four tips to match |
| `./sznet -observer verify` | Check the four histories with read-only credentials |
| `./sznet new carol` | Create a wallet on the client |
| `./sznet address carol` | Print a receiving address for another client |
| `./sznet sign alice carol 5 > gift.signed.json` | Sign against the leader’s replayed history without submitting |
| `./sznet submit < gift.signed.json` | Submit the exact signed payment and check the resulting block |
| `./sznet -home /path/to/lab status` | Use another network directory with any command |

Keep signed files private. A holder can submit the transfer while its nonce is current. A timeout or lost leader leaves the outcome uncertain. An unacknowledged proposal can still commit after recovery. Check the balances and history before signing anything again.

## Protecting keys and connections

### Encrypted wallets and node keys

Both commands use the [same key storage code](internal/vault/vault.go). Each key directory has an independent random 256-bit master key. An Argon2id-derived key wraps it in `keys/unlock.szk`. The fixed parameters follow the second profile in [RFC 9106 §4](https://www.rfc-editor.org/rfc/rfc9106.html#section-4), with a fresh 16-byte salt, 64 MiB, three passes and four lanes. Each seed uses [AES-256-GCM with a random nonce](https://pkg.go.dev/crypto/cipher#NewGCMWithRandomNonce). Authentication covers the format, role and file name. Keep the complete directory, including the envelope, together.

Use a password manager and a long random passphrase. The CLI accepts a single line of 12 to 1,024 bytes. Interactive entry uses the terminal so signed payments can still use standard input. For automation, pass `-pass-file /private/path` before the command. Use a regular file with mode `0600` or `0400`, stored separately from the keys and outside the repository. Never include the passphrase itself in command arguments.

Change each role to a different passphrase before splitting the network across hosts. Repeat the voter command for IDs 2 through 4.

```sh
./sznet passwd 1
./sznet passwd client
./sznet passwd observer
./sz passwd
```

The last command is for a separate single-producer chain. For unattended changes, use `-pass-file` and `-new-pass-file` before `passwd`. A change replaces only the master-key envelope. Old envelope backups still work with the corresponding old passphrase. Changing a passphrase cannot revoke an already copied key. Running processes retain the keys needed to sign. This lab provides no protection against a compromised host.

### Authenticated connections

[Transport configuration](internal/cluster/tls.go) requires TLS 1.3 with the hybrid P-384 and ML-KEM-1024 group. Both endpoints present dedicated ML-DSA-87 certificates. The client verifies the expected node by name and exact certificate. The server checks the client certificate against the role list. System trust roots, plaintext HTTP and classical-only exchange are excluded. Go negotiates the TLS record cipher separately from the on-disk cipher. See [Go TLS](https://pkg.go.dev/crypto/tls) and the [Go 1.27 release notes](https://go.dev/doc/go1.27#crypto/mldsa).

| Credential | Permitted requests |
| --- | --- |
| Voter 1–4 | Send Raft messages under that same voter’s signing identity |
| Wallet client | Read status and blocks, submit signed transfers |
| Observer | Read status and blocks only |

The public `network.json` contains pinned certificates and the trusted genesis. Verify its integrity out of band before distributing it. The certificates are valid for one year from generation and this lab has no automatic renewal or revocation service. Plan a fresh lab before expiry. The TLS keys are separate from the validator and wallet keys. Network endpoints, traffic sizes and timing remain observable.

## Migrate a stopped chain

The current binaries reject legacy plaintext keys during normal use. Migration copies into a **new directory** and leaves the original plaintext files in place. Keep a protected backup and stop every writer first. For a distributed Phase 2 network, the migration host needs one complete, trusted, offline directory with `network.json`, `client/` and the four current `node-N/` directories. Never run the old and migrated voters together.

```sh
go build -o sznet ./cmd/sznet
./sznet -home .sznet migrate .sznet-secure
./sznet -home .sznet-secure run 1
```

Repeat the run command for voters 2–4 in separate terminals. Use `./sznet -home .sznet-secure verify` and compare the reported tips with your pre-migration checkpoint on a settled network. Keep using the new home for subsequent commands. The importer checks the genesis keys, replays each committed prefix, preserves the Raft vote, term and log, and provisions new transport credentials.

For the original local chain, use these commands separately.

```sh
go build -o sz ./cmd/sz
./sz -home .sovereign-zero migrate .sovereign-zero-secure
./sz -home .sovereign-zero-secure verify
```

A failed migration can leave a partial destination. Retry into a fresh directory. Protect all old plaintext copies, including backups. Migration cannot undo earlier exposure.

## How consensus works

The network uses [etcd Raft](https://pkg.go.dev/go.etcd.io/raft/v3) with four fixed voting members. Three votes elect a leader. The leader validates a transfer, signs one block and proposes its exact bytes. Each voter saves Raft state to disk before sending acknowledgements. Raft requires a majority for commitment. Only committed entries advance the ledger. Every replica verifies the author, sender, previous hash, chain, nonce and balance before applying a payment.

| Available voters | Behaviour after the network settles |
| --- | --- |
| 4 | Elect a leader, commit and compare all histories |
| 3 | Elect a replacement and keep committing. The missing voter catches up from the log. |
| 2 or fewer | No majority. New payments cannot commit. Local reports may be stale. |

The trusted genesis manifest fixes the four ML-DSA-87 public keys, treasury and supply. Its SHA3-384 digest identifies the network. ML-DSA-87 signs transfers, leader-authored blocks, Raft messages and challenge-bound status reports. The network keeps the original transfer encoding, with a distinct chain ID and separate contexts for network blocks, peer messages and status. Each block contains the leader signature. A standalone block carries no portable quorum certificate.

The [node loop](internal/cluster/node.go) serialises proposals and applies committed blocks. [Storage](internal/cluster/state.go) rewrites a checksummed file atomically on each durable change. It restores the term, vote and log, then replays the committed prefix. Raft election entries do not create empty ledger blocks. History grows without compaction and client commands replay full histories, so keep experiments short.

### Trust and deployment

Raft handles crashes and lost connectivity under the assumption that voters follow the protocol. A compromised voter, malicious host or rollback of voter storage falls outside this model. The checksum detects accidental damage. It cannot establish freshness. Never roll back, clone or reset an active voter. A signed status is a local observation and can lag a majority. This version has no Byzantine fault tolerance, public discovery or independent audit.

For an isolated private LAN, pass four distinct private IPv4 endpoints in voter order at initialisation. The addresses below are examples. Use addresses assigned to the actual hosts.

```sh
./sznet init 10.42.0.11:18701 10.42.0.12:18701 10.42.0.13:18701 10.42.0.14:18701
```

Before first startup, assign separate passphrases as described above and distribute the files over a trusted channel. Install the same binary on each Linux machine. Keep the public manifest identical. Limit access to the four voters, wallet host and observer.

| Machine | Contents under its `.sznet/` directory |
| --- | --- |
| Voter N | `network.json` and only its own `node-N/` directory including encrypted keys and initial state |
| Wallet | `network.json` and `client/` with disposable wallet keys |
| Read-only verifier | `network.json` and `observer/` for `-observer` |

The automated tests use four processes on one Linux host. Separate physical hosts and internet deployments have not been tested.

## Development checks

```sh
go mod verify
go vet ./...
go test -race ./...
sh scripts/check.sh
go build -race -o sznet ./cmd/sznet
python3 scripts/network.py ./sznet
```

The migration check builds the [Phase 2 sources](https://github.com/vishwas37/Sovereign-Zero/tree/730d0cd170f1eab39f288a0c2e39e6d2cc592a2f) alongside the current binaries. Run `python3 -B scripts/migration.py /path/to/phase-2-source` to repeat it.

## Single-producer mode

The original `sz` command keeps the original block format and encrypts its keys and uses `.sovereign-zero/`. It has a single producer and no network. The two modes have independent genesis records, keys and balances.

### Run the original demo

Install [Go 1.27 or newer](https://go.dev/dl/) on Linux. The build fetches the pinned Go modules. No blockchain service or account is required.

```sh
go run ./cmd/sz demo
```

The demo creates three blocks in a temporary directory, reads them back and removes the directory. Alice starts with 1,000,000 SVRZ, sends Bob 250 and receives 40 back.

| Height | Event | Alice | Bob |
| ---: | --- | ---: | ---: |
| 0 | Genesis allocation | 1,000,000 | 0 |
| 1 | Alice sends 250 | 999,750 | 250 |
| 2 | Bob returns 40 | 999,790 | 210 |

### Start a persistent single-producer chain

```sh
go build -trimpath -o sz ./cmd/sz
./sz init
./sz pay alice bob 250
./sz balance bob
./sz status
./sz verify
```

The default directory is `.sovereign-zero/`. Override it with `./sz -home /path/to/new-directory init` and use the same flag before subsequent commands. Choose a new directory on a local filesystem with hard links and directory sync. Initialisation refuses to overwrite existing data. Each initialisation creates fresh keys and a distinct genesis hash.

### Sign separately from submission

```sh
./sz sign bob alice 40 > return.signed.json
./sz submit < return.signed.json
./sz balance alice
./sz balance bob
```

Signing leaves the balance unchanged. Submission adds one block. A second submission of the same line fails because Bob’s nonce has advanced. Keep pending signed payments private. Anyone holding one could submit it while its nonce is current.

| Command | Purpose |
| --- | --- |
| `./sz new carol` | Generate another wallet and print its address |
| `./sz address bob` | Print a public address for receiving test units |
| `./sz pay alice carol 5` | Sign and commit a positive integer transfer. A full address also works as the recipient. |
| `./sz block 1` | Print the stored JSON record at height 1. Use `verify` to check history. |
| `./sz verify EXPECTED_TIP` | Require the exact final hash recorded in a separate, trusted location |
| `./sz -help` | Show all commands |

### What the single-producer node checks

1. **Genesis** fixes the protocol version, block producer public key, treasury address and supply. Its hash identifies the local chain. Supply cannot increase after genesis.
2. **Transfers** bind the chain ID, sender public key, recipient, integer amount and next sender nonce. The node checks the signature, address syntax, balance and ordering. A valid address alone cannot establish that someone controls the corresponding wallet.
3. **Blocks** contain the height, parent hash, Unix time and either the genesis record or one signed transfer. The producer signs this header. Each block hash covers the entire signed record, including the producer signature.
4. **Storage** writes a complete record to a temporary file and syncs it before linking it into an unused block height. If two writers compete for the same height, only one can publish. Check the tip and balances before repeating any interrupted submission.
5. **Replay** starts at genesis and checks every record before accepting the state. Invalid signatures, broken links, gaps, malformed records and repeated transfers stop replay. A valid prefix still verifies after the newest blocks are deleted. An independently saved expected tip detects this rollback when checking that exact snapshot.

### Cryptographic scope

The [Go ML-DSA implementation](https://pkg.go.dev/crypto/mldsa) provides ML-DSA-87, a signature parameter set from [NIST FIPS 204](https://csrc.nist.gov/pubs/fips/204/final). Transfer and block signatures use distinct contexts. SHA3-384 identifies signed blocks and public keys. The address is `sz1` followed by the lowercase hexadecimal public-key digest. The post-quantum claim applies to the signature algorithm. This project has no independent audit or FIPS certification. All balances and transfers are readable.

The v1 signing format uses the ordered structs in [chain.go](ledger/chain.go) encoded with Go’s compact JSON encoder. Binary fields use standard padded Base64. Records on disk and signed payments on standard input have one trailing LF. This LF is outside the signed bytes and the block hash. Changing field names or order requires a new format version.

### Trust boundaries

- **Encrypted keys** live in `keys/*.seed` with mode `0600`. The producer and the two demo wallets all live on the same computer. The producer and wallet seeds share one local envelope. Keep it and the passphrase private.
- **Public history** lives in `blocks/`. A verifier can replay a copy of this directory without any private seeds. Keep trusted checkpoints separately. A replacement genesis is indistinguishable from a fresh chain without an external reference.
- **Availability** depends on the single producer. A producer can censor or reorder valid submissions. There is no fork choice, replicated storage, staking, mining or multi-validator finality. Each command replays the history, so this version suits short experiments.

### Check the original CLI and Go packages

```sh
go vet ./...
go test -race ./...
sh scripts/check.sh
```

The race detector on Linux requires a C toolchain. The [ledger tests](ledger/chain_test.go) exercise signature verification, replay, supply, file permissions, corruption and simultaneous submissions. The [CLI check](scripts/check.sh) uses fresh processes and a temporary directory to verify persistence and replay rejection.
