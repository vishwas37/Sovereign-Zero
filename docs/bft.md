# Phase 5 · Four-validator BFT lab

For **Phase 6**, use the [distributed testnet guide](distributed.md) to set up independent operators and automatic coordination.

[Overview](../README.md) · [Operator guide](operations.md) · [Rehearsal](../scripts/bft.py) · [Voting tests](../internal/cluster/bft_test.go)

This experiment asks whether an independent reader can verify a payment when one validator is unreliable. It uses four fixed validators, signed reports, two voting phases and an authenticated client that relays the messages. Keep all endpoints on loopback or an isolated private network. SVRZ is a disposable test unit.

## Start a fresh network

Install Go 1.27+ on Linux. Run from the checkout root. The automated rehearsal also requires Python 3.9+.

```sh
go build -o sznet ./cmd/sznet
./sznet -home .sz-bft init-bft
```

Use a fresh directory. The default addresses are 127.0.0.1 on ports 18701 through 18704. Stop a Raft lab using those ports or supply four different private IPv4 endpoints after `init-bft`. The manifest version `sovereign-zero/bft/v1` changes the chain ID. Never edit a Raft manifest to switch protocols. Raft history has no BFT certificates.

Run one command in each of four terminals. Enter the passphrase at the prompt.

```sh
./sznet -home .sz-bft run 1
./sznet -home .sz-bft run 2
./sznet -home .sz-bft run 3
./sznet -home .sz-bft run 4
```

In a fifth terminal, run the checks and create a payment. Save the full tip printed at commitment through an independent trusted channel.

```sh
./sznet -home .sz-bft preflight
./sznet -home .sz-bft pay alice bob 250
./sznet -home .sz-bft balance bob
./sznet -home .sz-bft -observer verify
./sznet -home .sz-bft explore
```

Bob should hold 250 SVRZ at height 1. Visit `http://127.0.0.1:8787/` on the same computer. The explorer labels BFT validators and requires three matching reports before displaying a verified history. It retains the last good view with a warning if agreement is lost. Stop the explorer with Ctrl+C. The [hosted recording](https://sovereign-zero-lab-04.quicktoast8192.chatgpt.site) remains a separate Raft demonstration.

## Offline verification

Export a short public history while at least three validators are reachable. The command automatically selects the observer credential.

```sh
./sznet -home .sz-bft proof > history.proof.json
```

On an offline machine, place a previously trusted copy of `network.json` in a directory called `trusted`. Bring the verifier binary and proof file. No validator, observer or wallet secrets are needed. Enter the independently recorded 96-character tip at the prompt.

```sh
printf 'Expected tip: '
read -r TIP
./sznet -home trusted check-proof "$TIP" < history.proof.json
```

The verifier recomputes the chain ID from the trusted genesis, replays every block, checks the sender and author signatures, checks each three-vote commit certificate and compares the resulting tip. A valid old prefix cannot establish freshness on its own. A checkpoint from a different height will fail. The 16 MiB export limit is for small lab histories. The proof contains public transaction data, including addresses and amounts.

## Voting rules

1. **Begin.** The coordinator obtains verified histories from at least three voters. It forwards missing certified blocks to reachable lagging voters. Each voter persists a strictly higher round for the next height before signing its report. The report includes its highest prepared certificate, if any.
2. **Prepare.** The coordinator presents three distinct signed reports and a candidate block. If any report contains a valid prepared certificate, the candidate must match the one with the highest prepared round. Each voter checks the proof, signatures, parent, amount and nonce, then records that it has voted before releasing a prepare signature.
3. **Commit.** A voter requires three distinct prepare signatures for the same candidate and active round. It saves that certificate before releasing its commit vote. Each vote binds the phase through the signature context and covers the chain, height, round, voter identity and candidate hash.
4. **Install.** A commit certificate contains exactly three distinct commit votes. Each replica verifies it before applying the payment and durably saving the new history. The client waits for three successful installation replies. A block hash excludes the vote list so different valid signer subsets yield the same tip.

Any two groups of three among four validators share at least two members. With at most one faulty validator, at least one shared member is honest. Durable promises prevent it from going back to an older round. A later quorum must carry forward evidence from a prior commit quorum. This is the intended safety argument. The implementation has no independent audit or formal verification.

The protocol borrows prepared certificates and view-change ideas from [Castro and Liskov’s Practical Byzantine Fault Tolerance](https://static.usenix.org/publications/library/proceedings/osdi99/full_papers/castro/castro_html/castro.html). Sovereign Zero uses a custom client relay, one transfer per block and explicit recovery. It does not implement the full PBFT protocol.

[Certificate checks](../ledger/finality.go) · [Voter state machine](../internal/cluster/bft_voter.go) · [Round coordinator](../internal/cluster/bft_client.go)

## Recovery

| Observation | Operator action |
| --- | --- |
| One voter is offline | Three responsive validators can progress. Restart the missing voter with its original state and keys. Run `./sznet -home .sz-bft sync` when all four are online. |
| Two voters are offline | Restore quorum. Never reduce the threshold or copy another voter’s state. |
| Payment timed out | Stop submitting. Check `-observer status`, balances and transaction history before signing again. A certificate may already exist. |
| A prepared payment remains | Use `./sznet -home .sz-bft recover` to complete a previously signed payment. This can change balances. It cannot create a fresh transfer. Verify the result before sending anything else. |
| A returned voter has missing or corrupt state | The voter refuses to bootstrap. Preserve the directory and investigate. Start a fresh disposable network if a trustworthy current image is unavailable. |

Use one active coordinator. A stalled, malicious or competing coordinator can interrupt progress. Round numbers come from the coordinator’s millisecond clock. A clock rollback or an excessively high promise can prevent a later attempt from advancing. There is no autonomous view-change timer. Block timestamps are author assertions. This small network replays complete histories, has bounded RPC timeouts and rewrites a checksummed, synchronised state file. A checksum cannot detect restoration of an old valid file.

## Private rehearsal checklist

- Keep validator roles under separate custody. Follow [key separation](operations.md#key-management) and the [private layout](operations.md#private-network-layout). Never duplicate a live signing identity. The single-machine demo assumes a trusted setup host.
- Run `./sznet -home .sz-bft preflight` in a quiet period. It uses the observer, checks the validity windows on all six TLS pins, verifies every history and requires four matching tips without outstanding prepared certificates. Record the chain ID, height, checkpoint and earliest certificate expiry.
- Exercise a stop, restart, catch-up and offline proof check. Compare checkpoints independently. Keep the loopback explorer private and restrict participation to provisioned identities.
- Before considering a public testnet, arrange independent protocol review, operator-controlled key generation, rollback-resistant storage, automated coordinator replacement, certificate rotation, resource controls and multi-host fault testing. A successful preflight cannot establish those properties.

No public network is launched by these commands.
