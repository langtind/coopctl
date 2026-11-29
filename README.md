# coopctl

A command line tool that reads your purchases in the Coop member app: every trip, and every line of every receipt.

The output is Markdown, so it reads well in a terminal and when an AI agent relays it into a chat. Every data command also prints JSON.

> coopctl is unofficial and not affiliated with Coop. It uses the undocumented API behind the Coop member app, so it can break when the app changes.

## Install

```bash
brew install langtind/tap/coopctl
```

Or with Go:

```bash
go install github.com/langtind/coopctl@latest
```

## Use

```bash
coopctl login
coopctl purchases
coopctl purchases --year 2026 --month 3
coopctl receipt <purchase-id>
coopctl receipt-pdf <purchase-id>
coopctl export --year 2026 > coop-2026.json
```

`coopctl login` prints an address on Coop's own login page. Log in there with your email, password and SMS code, and paste the address of the page the browser ends on (it says the page cannot be found, and the code is in its address). The login is stored in the system keyring and renews itself. `coopctl status` says whether one is stored.

Only purchases where Coop saw your member card or Coopay are there.

Set `COOPCTL_TOKEN` to use an access token without the keyring.

## Good to know

- **One login per machine.** Coop and REMA replace the refresh token at every renewal, and treat a reused one as stolen: the whole login is cancelled, on every device that shared it. So never copy the keyring entry or a token between machines, and never reuse a token captured from the phone app. Log in once on each machine, or move a login with `coopctl login move` (see below). The phone app keeps its own login and is not affected.
- **One login per profile.** `--profile <name>`, or `COOPCTL_PROFILE`, keeps a second login apart, such as another person's account: `coopctl login --profile kari`, then `coopctl purchases --profile kari`. Without it, the `default` profile is used.
- **Nothing is stored or sent elsewhere.** The tool talks only to Coop (`login.coop.no`, `coopay.coop.no`). Tokens stay in the system keyring or the encrypted file, or in the environment variable you set.

## On a server or in Docker

A Linux server or a container has no system keyring, so tell coopctl to keep the login in an encrypted file instead:

```bash
export CTLKIT_KEYSTORE_DIR=/data/keystore                # the login goes in /data/keystore/coopctl/
export CTLKIT_KEYSTORE_KEY="$(openssl rand -base64 32)"  # make it once, and keep it with the machine's other secrets
```

The file is readable by its owner only, encrypted with the key, and replaced in one step, so a renewal that is cut off never loses the login. The key is not stored with the file. Keep the directory on a volume, and the key in the environment, never in the image.

Log in once with a terminal attached. Paste the address the browser ends on, as on a desktop:

```bash
docker exec -it <container> coopctl login
docker exec -it <container> coopctl login --profile kari
docker exec <container> coopctl status
```

After that, a cron job in the container keeps the login alive.

### Move a login from your Mac

Instead of logging in again in the container, move the login you have on your Mac. It goes through the pipe only, never onto a screen or into a file, and is removed from the Mac once it is sent:

```bash
ssh <host> docker exec <container> coopctl status                              # check first: not logged in there yet
coopctl login move | ssh <host> docker exec -i <container> coopctl login receive
coopctl --profile kari login move | ssh <host> docker exec -i <container> coopctl login receive --profile kari
```

`login move` refuses to write to a terminal, and `login receive` to read from one. Each side takes its own `--profile`. A login that is in the container already is kept, and the one that came in dropped, unless you pass `login receive --replace`. When receiving fails, the login is on neither machine: log in again where you need it.

Never copy a login from one machine to another: Coop replaces the refresh token at every renewal, and the copy that renews first ends the login on the other.

## For agents

```bash
coopctl install-skill   # copies the skill to ~/.claude/skills
coopctl schema          # every command, flag and error kind as JSON
```

Add `--json` to a data command for one JSON document on stdout, and `--fields` to keep only some fields. A failed command exits with a code that says why: 2 wrong call, 3 not found, 4 not logged in, 7 service unavailable. With `--json` the error is a JSON document too.

## Develop

```bash
go build -o coopctl .
make check
```

## License

MIT
