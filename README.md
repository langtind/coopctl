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

- **One login per machine.** Coop and REMA replace the refresh token at every renewal, and treat a reused one as stolen: the whole login is cancelled, on every device that shared it. So never copy the keyring entry or a token between machines, and never reuse a token captured from the phone app. Log in once on each machine instead. The phone app keeps its own login and is not affected.
- **One account at a time.** The keyring holds one login per tool. To switch account, `logout` and `login` again.
- **Nothing is stored or sent elsewhere.** The tool talks only to Coop (`login.coop.no`, `coopay.coop.no`). Tokens stay in the system keyring, or in the environment variable you set.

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
