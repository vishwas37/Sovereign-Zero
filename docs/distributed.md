# Phase 6 · Independent validators

[Overview](../README.md) · [Rehearsal](../scripts/distributed.py) · [Voting rules](bft.md#voting-rules) · [Protocol tests](../internal/cluster/distributed_test.go)

Four operators run one validator each. A fifth role holds Alice’s and Bob’s test wallets. A sixth observes the network. Each generates its own keys and passphrase. The wallet can leave after submitting a payment. Validators take turns gathering votes and catch up from peers when they return.

**Use disposable keys and an isolated network.** This unaudited experiment assumes at most one faulty validator, durable local voting state and independently controlled hosts. It has fixed membership. A new v2 roster starts a new ledger with a separate chain ID. Keep existing Raft and BFT v1 homes intact.

## Try a disposable network

From the repository root on Linux with Go 1.27+ and Python 3.9+, choose one command.

```sh
python3 -B scripts/distributed.py
python3 -B scripts/distributed.py --docker
```

The first runs local processes. The second needs a Linux Docker engine. It builds a static binary and a temporary image, uses an internal bridge, mounts only the current role’s directory into each container and publishes no ports. Both runs create random passphrases, stop the next coordinator, check the successful slot in the proof, test loss of quorum, restore the voters and verify the history offline. The harness cleans up on exit. One host still controls all these test roles.

## Enroll each role

For separate machines, build the same revision on each host or distribute a verified build for its architecture.

```sh
go build -o sznet ./cmd/sznet
umask 077
mkdir -p .sz-six/public
```

Use a local filesystem with locking, atomic rename, hard links and directory sync. Synchronise clocks before starting. Assign each validator a fixed private IPv4 address. For the example below, restrict inbound TCP 18701 on each validator to the other validators, wallet and observer on the private network. Use loopback only for a single host, with a different port per voter. No public listener or port forwarding is needed.

Run **one line per host**. Replace the example addresses with the actual interface addresses. Each home must be new. Use a different passphrase for each role.

```sh
./sznet -home .sz-six/node-1 enroll 1 10.42.0.11:18701
./sznet -home .sz-six/node-2 enroll 2 10.42.0.12:18701
./sznet -home .sz-six/node-3 enroll 3 10.42.0.13:18701
./sznet -home .sz-six/node-4 enroll 4 10.42.0.14:18701
./sznet -home .sz-six/client enroll client
./sznet -home .sz-six/observer enroll observer
```

Each operator shares **only** their home’s `public.json`, named for the role. For example, voter 1 distributes `.sz-six/node-1/public.json` as `node-1.json`. Use authenticated channels and confirm who controls each role. Never distribute a home, passphrase, seed, key directory or voting state.

## Agree on the roster

Each operator collects the same six files in `.sz-six/public/` named `node-1.json`, `node-2.json`, `node-3.json`, `node-4.json`, `client.json` and `observer.json`. Preserve their original JSON encoding. On **every** host, run

```sh
./sznet assemble .sz-six/public > .sz-six/roster.json
```

The command prints a 64-character SHA3-256 fingerprint to standard error. Compare the entire fingerprint across all six operators via a separate trusted channel. Check endpoints, role assignments and the client’s treasury before accepting. Stop on any mismatch. The digest alone cannot authenticate an unknown operator.

Set `ROLE` to this machine’s directory name and paste the agreed fingerprint when prompted.

```sh
ROLE=node-1
printf 'Agreed fingerprint? '
read -r PIN
./sznet -home ".sz-six/$ROLE" join .sz-six/roster.json "$PIN"
```

Join checks the local keys, writes an encrypted pin and initialises voting state once. Network connections check that pin. Preserve the original trusted roster separately for offline verification. A failed join after writing the pin requires investigation. Never clear the pin to reset state or start a second copy of a voter.

## Start and observe

On each validator host, substitute its own ID, 1 through 4. Leave the command running or use the service below.

```sh
ID=1
./sznet -home ".sz-six/node-$ID" run "$ID"
```

On the observer, check all four histories and certificate validity. The explorer binds to the observer’s loopback interface at `http://127.0.0.1:8787/`. Keep it local. It has no HTTP login.

```sh
./sznet -home .sz-six/observer preflight
./sznet -home .sz-six/observer -observer status
./sznet -home .sz-six/observer explore
```

On the wallet host, sign and queue a payment.

```sh
./sznet -home .sz-six/client queue alice bob 250
```

Three acknowledgements mean the transfer has been queued. **Settlement requires a commit certificate.** Wait for the observer to report height 1 and use `-observer verify` with all four voters online. On the client, check Bob’s balance before sending the return payment. The `pay` command waits for three matching verified tips and checks the exact signed transfer at the queued height.

```sh
./sznet -home .sz-six/client balance bob
./sznet -home .sz-six/client pay bob alice 40
./sznet -home .sz-six/client balance bob
```

Bob should hold 210 SVRZ at nonce 1. With all four online, save the independently checked tip from the observer’s preflight output. Export a proof and check it later, even with the network stopped.

```sh
./sznet -home .sz-six/observer -observer verify
./sznet -home .sz-six/observer preflight
./sznet -home .sz-six/observer proof > history.proof.json
printf 'Trusted tip? '
read -r TIP
./sznet -home .sz-six/observer check-proof "$TIP" < history.proof.json
```

The observer unlocks its encrypted roster pin and compares it with `network.json` before replaying the proof. This check works offline, including after the transport certificates expire. The trusted tip remains essential. A proof alone cannot establish freshness.

### Verify without a private key

For a separate reader, copy only the public roster as `network.json` into a fresh directory and supply the original 64-character fingerprint and the 96-character tip independently. Use the trusted fingerprint agreed at enrollment. Never take both trust values from the proof provider without independent confirmation.

```sh
mkdir .sz-six/reader
cp .sz-six/roster.json .sz-six/reader/network.json
printf 'Agreed fingerprint? '
read -r PIN
printf 'Trusted tip? '
read -r TIP
./sznet -home .sz-six/reader check-proof "$TIP" "$PIN" < history.proof.json
```

Phase 5 retains its existing trusted-manifest command. An explicit Phase 6 fingerprint will fail against a Phase 5 manifest.

### Upgrade an existing Phase 6 lab

Stop new payments and use `preflight` to confirm matching tips and no unfinished transfers. Replace the binary on one host at a time, preserve the existing home and restart the same validator ID. Wait for a matching tip before moving on. Upgrade the wallet and observer too. No re-enrollment or balance migration is needed. Keep machine-generated files intact. Setup, state and lock files must be regular files. The CLI rejects final symlinks and refuses ambiguous network JSON.

Each BFT role has eight concurrent request slots on each validator. Most BFT submissions are capped at 96 KiB. A prepare request can carry three signed reports and has a 512 KiB limit. A busy role can receive HTTP 503. Check the pending flag and the ledger before retrying a payment. These limits apply after authentication. Continue to restrict the network at the host firewall.

## Run as a service

The optional [systemd unit](../deploy/sznet@.service) runs one validator per Linux host. Use a systemd version supporting `LoadCredential` and the `%d` credential directory. Create the dedicated `sovereign` user and group if absent. With the foreground process stopped, place the joined home at `/var/lib/sovereign/validator`, owned by that account with mode 0700. Keep the nested `node-N` directory intact. Run only one instance against this identity.

Provision the matching passphrase through a private channel into `/etc/sovereign/validator.pass` as a root-owned regular file with mode 0600. This allows unattended startup and makes the host’s root account part of the trust boundary. Use the interactive command if you prefer to keep the passphrase off disk. After checking the paths, install the unit as an administrator. Substitute the local ID.

```sh
ID=1
sudo install -m 0755 sznet /usr/local/bin/sznet
sudo install -m 0644 deploy/sznet@.service /etc/systemd/system/sznet@.service
sudo systemctl daemon-reload
sudo systemctl enable --now "sznet@$ID.service"
sudo systemctl status "sznet@$ID.service"
```

## Handover and recovery

- A slot lasts four seconds. The scheduled ID is `floor(UnixSeconds / 4) mod 4 + 1`. Each phase has a 700 ms budget. Clock skew, slow disks and high latency can delay progress. Time chooses a coordinator. Three distinct validator signatures still decide commitment.
- A new coordinator gathers signed reports and must carry forward the highest prepared certificate in its selected quorum. One block author and the coordinator may be different people. The wallet cannot issue votes. The observer can only read.
- Submit one payment at a time. Each voter stores one pending transfer at the next height. A competing prepared payment can take precedence. After any timeout or partial acknowledgement, inspect the history and pending flags before signing again. A payment can settle after the CLI exits.
- With two validators down, restore at least one with its original state. Each running voter polls once per second for the next missing certificate and verifies it locally. Wait for all four tips to agree before rerunning preflight. The manual `recover` command belongs to v1.
- Never roll back voting state, clone a validator or substitute a fresh key into an existing roster. Investigate storage errors offline. If a key or its latest voting state is lost, retire the affected network and start a fresh experiment. There is no automatic membership change or certificate renewal.
- Full history replay, single-payment slots and fixed network budgets limit scale. The experiment gives no guaranteed confirmation time, privacy of ledger contents or protection against a compromised host.
