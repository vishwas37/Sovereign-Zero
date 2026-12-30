# Sovereign Zero

**Phase 1 · Local blockchain · Go 1.27 · ML-DSA-87 · SHA3-384**

Sovereign Zero is a single-producer blockchain you can run on a Linux computer. Create a wallet, sign a transfer, inspect the block and reconstruct every balance from the blocks alone. The sender signs the transfer and a separate producer key signs the block.

> [!WARNING]
> This is an unaudited experiment with valueless test units called **SVRZ**. The node keeps unencrypted private seeds on disk. Use a private directory and disposable keys. There is no peer network, distributed consensus or protection against a malicious machine owner.

## Run the demo

Install [Go 1.27 or newer](https://go.dev/dl/) on Linux. The application uses only Go’s standard library. No blockchain service, account, API key or package installation is required.

```sh
go run ./cmd/sz demo
```

The demo creates three blocks in a temporary directory, reads them back and removes the directory. Alice starts with 1,000,000 SVRZ, sends Bob 250 and receives 40 back.

| Height | Event | Alice | Bob |
| ---: | --- | ---: | ---: |
| 0 | Genesis allocation | 1,000,000 | 0 |
| 1 | Alice sends 250 | 999,750 | 250 |
| 2 | Bob returns 40 | 999,790 | 210 |

## Start a persistent chain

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

## What the node checks

1. **Genesis** fixes the protocol version, block producer public key, treasury address and supply. Its hash identifies the local chain. Supply cannot increase after genesis.
2. **Transfers** bind the chain ID, sender public key, recipient, integer amount and next sender nonce. The node checks the signature, address syntax, balance and ordering. A valid address alone cannot establish that someone controls the corresponding wallet.
3. **Blocks** contain the height, parent hash, Unix time and either the genesis record or one signed transfer. The producer signs this header. Each block hash covers the entire signed record, including the producer signature.
4. **Storage** writes a complete record to a temporary file and syncs it before linking it into an unused block height. If two writers compete for the same height, only one can publish. Check the tip and balances before repeating any interrupted submission.
5. **Replay** starts at genesis and checks every record before accepting the state. Invalid signatures, broken links, gaps, malformed records and repeated transfers stop replay. A valid prefix still verifies after the newest blocks are deleted. An independently saved expected tip detects this rollback when checking that exact snapshot.

### Cryptographic scope

The [Go ML-DSA implementation](https://pkg.go.dev/crypto/mldsa) provides ML-DSA-87, a signature parameter set from [NIST FIPS 204](https://csrc.nist.gov/pubs/fips/204/final). Transfer and block signatures use distinct contexts. SHA3-384 identifies signed blocks and public keys. The address is `sz1` followed by the lowercase hexadecimal public-key digest. The post-quantum claim applies to the signature algorithm. This project has no independent audit or FIPS certification. All balances and transfers are readable.

The v1 signing format uses the ordered structs in [chain.go](ledger/chain.go) encoded with Go’s compact JSON encoder. Binary fields use standard padded Base64. Records on disk and signed payments on standard input have one trailing LF. This LF is outside the signed bytes and the block hash. Changing field names or order requires a new format version.

### Trust boundaries

- **Keys** live in `keys/*.seed` with mode `0600`. The producer and the two demo wallets all live on the same computer. Anyone with access to these seeds can act as their owners. Never publish them.
- **Public history** lives in `blocks/`. A verifier can replay a copy of this directory without any private seeds. Keep trusted checkpoints separately. A replacement genesis is indistinguishable from a fresh chain without an external reference.
- **Availability** depends on the single producer. A producer can censor or reorder valid submissions. There is no fork choice, replicated storage, staking, mining or multi-validator finality. Each command replays the history, so this version suits short experiments.

## Check the implementation

```sh
go vet ./...
go test -race ./...
sh scripts/check.sh
```

The race detector on Linux requires a C toolchain. The [ledger tests](ledger/chain_test.go) exercise signature verification, replay, supply, file permissions, corruption and simultaneous submissions. The [CLI check](scripts/check.sh) uses fresh processes and a temporary directory to verify persistence and replay rejection.

Phase 2 will need a validator trust model, a consensus engine and tests across independently operated nodes before any public testnet.
