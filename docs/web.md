# The web pages

Reference. What the pages at `/ui/` show and do, how they sign in, and what protects them. They are one HTML file, one script and one style sheet, compiled into the program (`internal/server/ui`); they use only the API of [api.md](api.md) and keep nothing of their own.

Built so far (O8 in [spec.md](spec.md)): the **admin pages**, and **Browse**, which any account may open. **Not built:** the files of the format `oci` (its images and tags), the page of one component, search, the lines to set up a client, and forms to change the settings; each of those needs calls that the API does not have yet.

## Open them

`http://<server>:<port>/ui/` (`/ui` is the same page). The page asks for one of:

| What | Result |
|---|---|
| an account and its password | a token of 1 hour with what the account's grants allow, made by `POST /api/v1/login`. **A password never gives the action `admin`** ([access.md](access.md)), so for an admin this signs in and says that an admin token is needed |
| a token | used as it is. The admin pages need a token of an admin account with the action `admin` on every repository (`godepot new-token root -life 1h -repositories '*' -actions admin`, [api.md](api.md)) |

Any valid token opens **Browse**; the admin pages (below) show only for an admin token, and are `Not found` for another. Sign out clears the token.

## The pages

**Browse** (`#browse`, for any token) shows `GET /api/v1/browse`: the repositories the token may read at their root, each a link to `#browse/<name>`, which shows `GET /api/v1/browse/<name>`: the files with their size, digest (the first 12 characters, the whole one when the pointer rests on it), component, version, who made them and when, 100 at a time with a button **More**, and a field "path begins with". It changes nothing. It lists the files of `raw`, `go`, `pypi`, `npm` and `maven` repositories; for a group, and for `oci`, the API says so and the page shows its words.

The other five are for an admin and read and write through the calls named here.

| Page (`#name`) | Shows | Does |
|---|---|---|
| Accounts (`#accounts`) | `GET /api/v1/accounts` | makes an account (`POST /api/v1/accounts`: name, user or robot, admin); disables or enables one |
| Tokens (`#tokens`) | `GET /api/v1/tokens?all=1`, never a secret | makes a token (`POST /api/v1/tokens`: account, repositories, actions, hours, note) and shows its secret **once**, in the page; revokes one |
| Repositories (`#repositories`) | `GET /api/v1/repositories` | nothing: set repositories up with the API ([settings.md](settings.md)) |
| Audit log (`#audit`) | `GET /api/v1/audit?limit=100`, the newest 100 rows | nothing |
| Trash (`#trash`) | `GET /api/v1/trash`, with the days items are kept | restores an item, or empties it now (after a question) |

Times are shown in UTC, as ISO 8601. A refusal of the server is shown as the server words it. Items that come from the [users file](users-file.md) or the directory cannot be changed, and the page shows the server's `409`.

## What protects them

| Risk | What is done |
|---|---|
| A page of another site makes the browser send a request (forgery) | The token goes in the `Authorization` header that the script sets, never in a cookie, and every call is made with `credentials: "omit"`. A request that another site makes has no header, so it is answered `401`, whatever cookie the browser holds. The pages set no cookie |
| A script in the page | `Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`: no inline script or style, no other origin, no form that leaves the page, no frame. Everything that the server sends is put into the page as text (`textContent`), never as HTML |
| The token is stolen from the browser | It lives in the memory of the page only: not in `localStorage`, `sessionStorage` or a cookie. A reload asks again |
| Content that users upload runs in the origin of the pages | Files of the repositories are served with `Content-Security-Policy: sandbox` and `nosniff` ([raw.md](raw.md)), which the pages' own files do not need |
| Other | `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, `Cross-Origin-Opener-Policy: same-origin`, `Cache-Control: no-cache`; only `GET` and `HEAD` (`405` otherwise); any other address under `/ui/` is `404` |

Over plain HTTP the token crosses the network in the clear, as it does for any client: use HTTPS ([tls.md](tls.md)).

## What was run

2026-12-10, on `main` plus this change, with Chromium's engine in the Claude desktop app's browser pane, against a godepot on a three-node rqlite cluster and blobgate 0.17.0: sign in with a password (an account of an admin: the message that an admin token is needed; the one `403` of the browser console came from this, in a first version that asked for the scope itself); sign in with an admin token; make an account, disable it; make a token (its secret shown once), revoke it; the repositories (none: "Nothing here"), audit and trash pages. No policy violation was logged in the console. `TestWebPages` (`internal/server`) checks the headers of every file, that the page and the script have no inline script or style, no `innerHTML`, no cookie, no web storage, the `404` and `405` answers, and that a request with a cookie and no header is `401` and changes nothing.

**Run 2026-12-15** (Browse; Chromium's engine in the browser pane, godepot with three rqlite nodes and blobgate 0.19.3, 131 files in a `raw` repository and an empty `maven` one): a token of an account that may read only `files`: Browse listed `files` only, no admin page in the menu, `#accounts` said `Not found`; the page showed 100 files and **More** brought the other 31 (131 in all, the button gone); the prefix `readme` showed the one file; an admin token still landed on Accounts, with Browse first in the menu and both repositories in it. No error in the console. `TestBrowseShowsWhatTheTokenMayRead` (`internal/server`) does the API: the lists by token, the prefix and the pages (`next`), a token limited to some paths, the same `404` for a repository that is not there and one that may not be seen, `401`, `400` and `405`.

**Not run:** a phone or a narrow window beyond the pane's width; a browser other than Chromium; the pages over HTTPS; many thousands of accounts or tokens (the lists are not paged, except the audit log's 100 rows); the pages for an account that is not an admin beyond the message.
