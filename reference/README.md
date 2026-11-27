# Reference

The API behind the Coop member app (iOS app 5.0.1), as it was observed. The client in `internal/coop` is written from this directory and never from a guess.

## Verified

Observed 2026-11-27 by capturing the iOS app's traffic, and confirmed the same night with direct requests.

### Login (Auth0 at login.coop.no)

- The app logs in with authorization code and PKCE (S256) against `https://login.coop.no/authorize`, with the public client `7WrQEdeXwUudArpQVjmZEvrTgVs1WkRr`, `redirect_uri=https://login.coop.no/ios/no.coop.Coop-Medlem/callback`, `audience=https://api.coop.no`, `scope=openid profile email phone offline_access`, `prompt=login`. The user gives email, password and an SMS code on Auth0's universal login pages.
- In a desktop browser the redirect page answers 404, and the code and state are in its address.
- `POST /oauth/token` with JSON `{grant_type: authorization_code, client_id, code, code_verifier, redirect_uri}` answers `access_token`, `refresh_token`, `id_token`, `expires_in: 86400`. No client secret.
- The access token is a JWT with `exp` 24 hours ahead and `aud` `https://api.coop.no`.
- `POST /oauth/token` with JSON `{grant_type: refresh_token, client_id, refresh_token}` works outside the app. It returns a new access token and a **new refresh token** (rotation).
- Using an old refresh token after it was rotated answers `403 invalid_grant "Unknown or invalid refresh token."`, and after that the newest refresh token of the same login is refused too: reuse ends the whole login (Auth0 reuse detection).
- The app also trades the login for a second token for its home screen widget (`grant_type urn:ietf:params:oauth:grant-type:token-exchange`, client `Jju0pQZk8NyprfuPfQm8Lp4HHSblqZeg`, audience `urn:fdc:coop.no:20260108:qrcode`). coopctl does not need it.

### Requests to coopay.coop.no

Every request sends `X-Token: <access token>`, `X-DeviceId: <uuid>` and a `User-Agent` that starts like the app's, `iPhone(<ios>)/Coop(<version>)/<build>`. A User-Agent that does not start like that gets an HTML 403. Text after it is accepted. Any UUID works as device id; without one, coopay answers `PERMANENT_ERROR`.

| Request | Answer |
| --- | --- |
| `GET /user/pay/history/month?year=Y&month=M` | `{resultCode, errorCode, errorMessage, purchases[], aggregatedTotalSum, aggregatedTotalDiscount}`. Each purchase: `summaryId, hasWarranty, chainId, storeName, dateTime, totalSum, totalDiscount`. Newest first. Month 13 answers 200 with `PERMANENT_ERROR/INVALID_REQUEST` |
| `GET /user/pay/history/details?summaryId=<id>` | `{resultCode, receiptId, summary{..., memberBonuses[{name, amount}], lines[{quantity, name, discount, price}]}}`. An unknown id answers 200 with `TEMPORARY_ERROR/UNEXPECTED_SERVER_ERROR` and no summary |
| `GET /user/pay/history/receipt.pdf?receiptId=<receiptId>` | The receipt as a PDF. An unknown id answers 200 with a line of text |
| `GET /user/pay/history/dashboard` | The latest purchases. Not used |
| `GET /user/pay/history/list?n=6` | The latest n purchases. Not used |
| any, with a bad token | 401 `{resultCode: PERMANENT_ERROR, errorCode: INVALID_TOKEN}` |

- Amounts are strings with a decimal comma and a no-break space between thousands: `"2 275,75"`.
- `dateTime` has no year: `"31. October 12:49"`, in Norwegian time.
- A line's `price` is what was paid for it, after its `discount`: the prices add up to `totalSum` on all 273 receipts of 2026 that were checked.
- A `summaryId` has a prefix and a slash: `A0:/coop-1234567-1-123456`, or `A27:7080001234567-9-123456-1234/coop-1234567-9-123456`. The part after the last slash is the `receiptId` the PDF takes.
- The history went back at least to December 2025.

## Reported by others

Nothing.

## Unverified

- How long a refresh token lasts when it is not used. Auth0's default is long, but Coop's setting is unknown.
- Whether a 401 is what an expired access token gets on every path. The client renews on 401 only.
- Whether purchases older than about a year are kept.
