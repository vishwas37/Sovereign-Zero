<p align="center">
  <img src="docs/assets/sovereign-zero.webp" width="100%" alt="Sovereign Zero — Post-quantum blockchain">
</p>

<p align="center">
  <a href="https://github.com/vishwas37/Sovereign-Zero/actions/workflows/check.yml"><img src="https://github.com/vishwas37/Sovereign-Zero/actions/workflows/check.yml/badge.svg?branch=main" alt="Current GitHub Actions status on main"></a><br>
  <a href="#distributed-testnet"><img src="docs/assets/badges/phase.svg" alt="Phase 06"></a>&nbsp;
  <a href="go.mod"><img src="docs/assets/badges/go.svg" alt="Go 1.27+"></a>&nbsp;
  <a href="#network-communication"><img src="docs/assets/badges/test-network.svg" alt="Test Network"></a>
</p>

<p align="center">
  <a href="https://sovereign-zero-lab-04.quicktoast8192.chatgpt.site"><b>Open Explorer ↗</b></a> ·
  <a href="#distributed-testnet"><b>Phase 6</b></a> ·
  <a href="#run-the-demo"><b>Run the demo</b></a> ·
  <a href="#the-svrz-token"><b>SVRZ</b></a> ·
  <a href="#network-communication"><b>Communication</b></a> ·
  <a href="#security-and-encryption"><b>Security</b></a> ·
  <a href="#test-results"><b>Test results</b></a> ·
  <a href="docs/operations.md"><b>Operator guide</b></a>
</p>

**The wallet closes. The next coordinator goes offline. Does the payment still land?**

Sovereign Zero is a four-validator blockchain lab written in Go. In Phase 6, Alice can send a signed payment and leave. If the next coordinator is offline, another validator can finish the round with the other two. Bring the fourth validator back and watch it verify the blocks it missed.

> [!IMPORTANT]
> **SVRZ is a test token with no monetary value.** This unaudited project is for experiments on loopback or an isolated private network. Use disposable keys.

## Distributed testnet

**Phase 6 · Three votes, four validators, six independent key stores.** Each operator generates keys locally. The four validators, wallet and read-only observer agree on a fingerprint before joining. Only public enrollment records travel between operators.

Run the [takeover experiment](scripts/distributed.py) from the repository root on Linux with Go 1.27+ and Python 3.9+.

```sh
python3 -B scripts/distributed.py
```

| Step | What to look for |
| --- | --- |
| Stop the next coordinator and queue 250 SVRZ | The wallet exits after three acknowledgements. The payment is still pending. |
| Leave three validators running | A later coordinator collects three commit votes. The proof records the successful slot. |
| Stop a second validator | Two cannot finalise a new transfer. |
| Restart both validators | They fetch missing certificates without a wallet command. Bob returns 40 SVRZ and finishes with 210. |
| Stop all four | The observer checks the exported history against its pinned roster and trusted tip. A separate reader repeats the check without keys. |

For isolated containers, run `python3 -B scripts/distributed.py --docker`. For separate machines, follow the [private testnet guide](docs/distributed.md). Use a fresh network. The existing Raft and Phase 5 chains keep their original rules and identities.

[Enroll operators](docs/distributed.md#enroll-each-role) · [Run a validator service](docs/distributed.md#run-as-a-service) · [Review the handover tests](internal/cluster/distributed_test.go)

## Byzantine fault tolerance

**Phase 5** adds an experimental consensus mode for a fixed set of four validators. It assumes at most one faulty validator. Three distinct ML-DSA-87 signatures on the same block and round form the commit certificate. The wallet coordinates the votes. Each validator checks the evidence independently.

From the repository root on Linux with Go 1.27+ and Python 3.9+, run the [four-process rehearsal](scripts/bft.py).

```sh
python3 -B scripts/bft.py
```

| Experiment | Expected result |
| --- | --- |
| Send 250 SVRZ, then stop voter 1 | The three remaining voters settle Bob’s 40 SVRZ return payment. |
| Stop a second voter | A new payment cannot collect a quorum. |
| Bring voters back | A returning voter imports missing certificates. Bob ends with 211 SVRZ after a final 1 SVRZ transfer. |
| Shut down the network | A verifier with the trusted manifest and checkpoint accepts the exported history and rejects a duplicate signer. |

Use `./sznet -home .sz-bft init-bft` to create a separate network. Existing `init` homes continue to use Raft. The hosted explorer shows the recorded Phase 4 run. The local explorer can follow either protocol.

[Set up Phase 5](docs/bft.md) · [Verify a proof offline](docs/bft.md#offline-verification) · [Review the voting rules](docs/bft.md#voting-rules) · [Read the fault tests](internal/cluster/bft_test.go)

## Block explorer

**[Open Sovereign Zero Explorer ↗](https://sovereign-zero-lab-04.quicktoast8192.chatgpt.site)** to browse 24 recorded blocks and eight accounts from the Phase 4 Raft network. No installation required.

To run the same read-only **Phase 4** demo locally, use Go 1.27+ from the repository root.

```sh
go run ./cmd/sznet explore-demo
```

Open **`http://127.0.0.1:8787/`**. The binary serves the [recording](internal/explorer/web/snapshot.json) and all assets locally. You don’t need a wallet, password or running voter.

**Find the handover.** Press `/`, enter `13` and follow the previous block link. Voter 04 signed block 12. After it stopped, voter 03 signed block 13. Open the transfer ID or either account to see how the payment fits into the ledger.

| View | What to try |
| --- | --- |
| Overview | Select the last 8, 16 or 24 blocks and open a point on the volume chart. |
| Blocks and transfers | Look up a height, block hash or transfer ID. Follow the previous hash back to genesis. |
| Accounts | Check the treasury, balances, outgoing nonces and the history of each address. |
| Voters | Compare signed tip reports, reported leaders and election terms. |

For **live data**, [start the four voters](docs/operations.md#start-four-voters) and run `./sznet explore` with the observer passphrase. Three matching reports and a verified replay are required to display a new history. If agreement is lost, the explorer flags the last verified view as stale. The local HTTP port has no login. Keep it on a trusted machine. [Observer setup and trust limits](docs/operations.md#block-explorer)

## Run the demo

On Linux with [Go 1.27+](https://go.dev/dl/) and Python 3.9+, run the following in a terminal.

```sh
git clone https://github.com/vishwas37/Sovereign-Zero.git
cd Sovereign-Zero
python3 scripts/network.py
```

The [demo](scripts/network.py) builds the Go binary, starts four processes on temporary ports and gives each voter a separate key directory. It stops the leader, takes away quorum, restarts all four voters and races two payments. A returning voter then catches up on eight missed blocks. Look for **`4 voters agree` at `height=12`** and a final `PASS`. The demo removes its temporary files on exit.

Want to keep the chain? [Start a persistent network](docs/operations.md#start-four-voters), [migrate an existing chain](docs/operations.md#migrate-an-existing-chain) or [run a single producer](docs/operations.md#single-producer-mode).

## The SVRZ token

Each fresh chain starts with **1,000,000 SVRZ**. Alice receives the entire supply at genesis. Bob starts at zero. The four voters each hold a copy of the same balances, so adding the copies together would count every token four times.

<img src="docs/assets/svrz.svg" width="100%" alt="Alice starts with 1,000,000 SVRZ. She sends Bob 250 and receives 40 back. Alice ends with 999,790 and Bob with 210.">

| Property | Rule enforced by the ledger |
| --- | --- |
| Supply | Fixed at genesis. No later issuance, mining rewards or staking rewards. |
| Precision | Whole units only. The smallest transfer is 1 SVRZ. |
| Fees | Zero. The recipient gets the full amount deducted from the sender. |
| Address | `sz1` followed by the 96 lowercase hexadecimal characters of the public key’s SHA3-384 hash. |
| Spending | The sender must sign, hold enough SVRZ and use the next account sequence number, called a nonce. Self-transfers fail. |
| Scope | A payment is bound to one chain ID. Starting a second lab creates a separate ledger. |

On a fresh [running network](docs/operations.md#start-four-voters), reproduce the example with the wallet CLI.

```sh
./sznet pay alice bob 250
./sznet pay bob alice 40
./sznet balance alice
./sznet balance bob
./sznet verify
```

Both accounts now have nonce `1`. Each wallet sent one payment. Receiving tokens leaves the recipient’s nonce unchanged.

[Supply and transfer rules](ledger/chain.go) · [Genesis and block format](ledger/network.go) · [Wallet commands](docs/operations.md#wallet-commands)

## Network communication

The wallet, voters and read-only observer have distinct credentials. They communicate over **mutually authenticated HTTPS**. The diagram and steps below describe Raft. In [Phase 5](docs/bft.md#voting-rules), the wallet relays votes. In [Phase 6](docs/distributed.md), that job rotates among validators every four seconds.

<img src="docs/assets/communication.svg" width="100%" alt="A wallet submits a signed transfer to the elected leader. The leader exchanges Raft messages with three followers. An observer can read status and blocks from any voter.">

| Request | Who can send it | What crosses the connection |
| --- | --- | --- |
| `GET /status` | Wallet, observer, Phase 6 validators | A fresh challenge and a signed reply with node ID, leader, term, chain ID, height and tip hash. |
| `GET /block/{height}` | Wallet, observer, Phase 6 validators | A committed block at height 1 or above. The trusted manifest supplies height 0. |
| `POST /bft/queue` | Phase 6 wallet | Submit one signed payment for the next height. |
| `POST /bft/{begin,prepare,commit}` | Phase 5 wallet or Phase 6 scheduled validator | Gather signed reports, prepare a candidate and collect commit votes. |
| `POST /bft/install` | BFT wallet or Phase 6 validators | Deliver a certificate for independent verification. |
| `POST /submit` | Wallet, Raft only | One signed payment. The leader returns the signed block after commitment. |
| `POST /raft` | Raft voters | Signed election, heartbeat and replication messages. The sender must match the TLS identity. |

### From signature to commitment

1. **Sign.** The wallet replays the leader’s history against its signed tip. It signs the chain ID, sender public key, destination, amount and next nonce. The private key stays on the wallet host.
2. **Replicate.** The leader checks the payment, signs a block linked to its parent and proposes the exact bytes through [etcd Raft](https://pkg.go.dev/go.etcd.io/raft/v3). Voters persist their log updates before acknowledging them.
3. **Commit.** Three of four voters form a majority. For a new block, the leader and two followers are enough. Each replica checks the committed block and payment before applying the balance changes.
4. **Verify.** The wallet checks the returned payment and block against a fresh signed tip. Running `./sznet -observer verify` independently replays all four histories and requires matching tips.

> [!NOTE]
> **Three voters can commit. Four are needed for the full comparison.** If only two can communicate, new commits stop. A timed-out payment may still commit after recovery. Check history and balances before signing again.

[Client](internal/cluster/client.go) · [Message handling](internal/cluster/wire.go) · [Consensus loop](internal/cluster/node.go) · [Persistent state](internal/cluster/state.go)

## Security and encryption

A signature tells the verifier who authorised a payment. Encryption protects the connection carrying it and the secret keys used to sign it. Anyone who holds a copy of the ledger can still read the transfers.

| Layer | Mechanism | What it protects |
| --- | --- | --- |
| Signatures | **ML-DSA-87** | Transfers, blocks, voter messages and status replies use distinct signing contexts. TLS certificates have separate keys. |
| Key exchange | **P-384 + ML-KEM-1024** | Both endpoints require the hybrid TLS group. A peer offering only classical key exchange cannot connect. |
| Transport | **Mutual TLS 1.3** | Each side verifies a pinned certificate. The server also checks which requests that role may send. Go negotiates the TLS record cipher separately. |
| Key storage | **AES-256-GCM** | Each directory has an independent random master key. Encrypted seed files authenticate the format, role and filename. |
| Passphrases | **Argon2id** | A fresh 16-byte salt, 64 MiB of memory, three passes and four lanes derive the key that protects the master key. |
| Ledger integrity | **SHA3-384** | Each block commits to its predecessor. Replay checks the links, signatures, supply and account sequence. |

**Phase 6 checks.** Each request checks certificate validity, even over an existing connection. Voters limit concurrent requests per identity and reject ambiguous JSON before acting on it. An offline reader can check the agreed roster fingerprint and the trusted chain tip [without any private keys](docs/distributed.md#verify-without-a-private-key).

**Where trust remains.** Raft tolerates crashes under the assumption that voters follow the protocol. It offers no Byzantine fault tolerance. A leader signature alone cannot prove majority agreement. The separate BFT mode checks commit certificates and depends on durable voting state, independent validator keys and an available coordinator. Its protocol has no formal proof or independent audit. Protect the genesis manifest, voter state and unlocked hosts. History and Raft logs are readable on disk, and network timing and endpoints remain visible.

Both CLIs prompt privately for passphrases. Phase 6 uses a separate passphrase per operator. The older lab initialisers use one passphrase across the lab. [Separate the roles](docs/operations.md#key-management) before distributing directories. Certificates expire after one year and have no automatic renewal.

<details>
<summary><b>Standards and implementation references</b></summary>

- [NIST FIPS 204 · ML-DSA](https://csrc.nist.gov/pubs/fips/204/final) and [Go’s signing implementation](https://pkg.go.dev/crypto/mldsa)
- [NIST FIPS 203 · ML-KEM](https://csrc.nist.gov/pubs/fips/203/final), [Go TLS](https://pkg.go.dev/crypto/tls) and [Sovereign Zero’s TLS configuration](internal/cluster/tls.go)
- [RFC 9106 §4 · Argon2id](https://www.rfc-editor.org/rfc/rfc9106.html#section-4), [Go AES-GCM](https://pkg.go.dev/crypto/cipher#NewGCMWithRandomNonce) and [key storage](internal/vault/vault.go)

These links identify the algorithms and code in use. Sovereign Zero has no independent security audit or FIPS certification.

</details>

## Test results

**60 Go tests and subtests passed under the race detector** in the Phase 6 local run, including 39 top-level tests and 21 subtests. The process-level checks run separately. See the [current CI status](https://github.com/vishwas37/Sovereign-Zero/actions/workflows/check.yml).

| Suite | Result | What it checked |
| --- | ---: | --- |
| [Ledger](ledger/chain_test.go) | **22 passed** | Supply conservation, altered records, duplicate transfers, chain binding and concurrent writes |
| [Cluster](internal/cluster/cluster_test.go) and [TLS](internal/cluster/tls_test.go) | **16 passed** | Voter identity, disk recovery, stale replies, certificate checks, role permissions and downgrade rejection |
| [BFT protocol](internal/cluster/bft_test.go) | **5 passed** | Conflicting votes, restart safety, proof binding, storage failure and interrupted delivery |
| [Distributed protocol](internal/cluster/distributed_test.go) | **5 passed** | Queue persistence, coordinator rotation, interrupted rounds, role permissions and roster pinning |
| [Defensive checks](internal/cluster/hardening_test.go) | **6 passed** | Strict messages and proofs, configuration limits, regular files, certificate roles, expiry and request limits |
| [Distributed processes](scripts/distributed.py) | **Passed** | Independent enrollment, wallet exit, automatic takeover, catch-up, quorum loss and offline verification |
| [BFT network](scripts/bft.py) | **Passed** | Four processes, quorum loss, catch-up, preflight checks, explorer and offline verification |
| [Key storage](internal/vault/vault_test.go) | **2 passed** | Incorrect passphrases, file permissions, modified ciphertext and passphrase changes |
| [Explorer](internal/explorer/view_test.go) | **4 passed** | Matching reports, stale history, rollback detection, read-only routes and consistency of the recording |
| [Single-node CLI](scripts/check.sh) | **Passed** | Restart, duplicate rejection and comparison with a trusted checkpoint |
| [Four-node network](scripts/network.py) | **Passed** | Elections, failover, quorum loss, competing spends, restart, catch-up and observer-only explorer recovery |
| [Migration](scripts/migration.py) | **Passed** | Both legacy modes kept addresses and committed tips, accepted another transfer and changed passphrases |

The [CI workflow](.github/workflows/check.yml) runs a package-level check against published Go advisories, verifies module checksums and exercises the network in a private Docker environment. Passing those checks does not establish that the consensus protocol is safe under all faults.

### What happened when the leader stopped?

In [GitHub Actions run 52709850966](https://github.com/vishwas37/Sovereign-Zero/actions/runs/52709850966), voter 1 recorded the first payment. The test stopped it. Voter 2 won the next election and recorded Bob’s return payment. With two voters offline, the ledger held at height 2.

<img src="docs/assets/quorum.svg" width="100%" alt="Selected test checkpoints. Voter 2 replaces voter 1. Two remaining voters cannot advance beyond height 2. After restart, the network reaches height 12 and the missing voter catches up.">

The run ended with all four tips beginning `38bc7826671c40ec`. Fresh keys and election timing mean your leader IDs and hashes will vary. **Agreement within your run is the test.** The four processes ran on one Linux host. Separate physical machines and the public internet remain untested.

[Latest checks on main](https://github.com/vishwas37/Sovereign-Zero/actions/workflows/check.yml) · [Reproduce the tests](docs/operations.md#reproduce-the-tests) · [Read the workflow](.github/workflows/check.yml)

---

<p align="center">
  <b>SOVEREIGN ZERO</b> &nbsp; / &nbsp; <a href="#run-the-demo">Run the demo</a> &nbsp; / &nbsp; <a href="docs/operations.md">Operator guide</a> &nbsp; / &nbsp; <a href="https://github.com/vishwas37/Sovereign-Zero/issues">Issues</a>
</p>
