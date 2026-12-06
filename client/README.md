# paper-feed client

An Android paper reader for e-ink devices such as the Boox Note Air. Each day it downloads the
papers a Paper Feed server rated for the topics you picked, and it ranks them on the device by
what you read, like and skip. The server is in [`../server`](../server), and the format they share
is [`docs/catalog-v1.md`](../docs/catalog-v1.md).

## Privacy

- The app downloads static files with plain `GET` requests: `v1/index.json` and the day files of
  the topics you picked. Each request carries the `User-Agent: PaperFeed/<version>` header and the
  headers Android adds itself. It has no query string, cookie, account or device ID.
- Your likes, reading history, learned weights and topic list never leave the device. The ranking
  runs on the device.
- The server operator can see which topic files your IP address downloads, as for any static
  website. Over a pairing code, `paperfeed serve` sees each request come from the tunnel on
  loopback rather than from your IP address. The relay sees both IP addresses but cannot read
  the requests.
- A pairing code is the only key to its catalog. The app keeps it in its private storage, which
  Android backup leaves out, and hides it in Settings. It goes into no URL, header, error or log.
  Each refresh, and each **Load topics**, opens one Tailcat tunnel inside the app, with no VPN,
  and closes it afterwards. To reach the relay, the app downloads Tailcat's public relay list
  from `tailcat.dev`.
- PDFs and web pages come straight from the links in the catalog, which point at the publisher,
  not at the server. The app trusts those links, so use a server you run or trust. To catch a
  catalog that by mistake links PDFs to itself, the app ignores a PDF link on the server's own host
  name, in any case and with or without a final dot, and that paper shows **Open page** instead.
  The check compares names only when a day file is read. Another name or IP address for the
  server, a publisher link that redirects to it, or a link saved before the check still gets
  through.
- Requests for catalog files follow no redirect, so they reach only the catalog paths on your
  server. PDFs never go through the tunnel.
- The APK holds no API key or other secret.

## Install

Download `paper-feed.apk` from a [release](../../../releases) or the `paper-feed-catalog-apk` artifact of
a successful [main build](../../../actions/workflows/build.yml?query=branch%3Amain). Unzip the
artifact before opening the APK on the device. CI uses the same signing key and increasing
version codes, so a newer CI APK installs over the old one and keeps your reading data.

## Set up

Pairing codes require a build with Tailcat support. Release v17 accepts web addresses.

1. On the server, print its pairing code with `sudo cat /run/paperfeed-tailcat/code`, and copy
   the code to the device.
2. Tap **Settings** on the feed.
3. Paste the pairing code. The app hides it.
4. Tap **Load topics**. The app downloads the server's topic list through Tailcat.
5. Tap each topic you want to read, and tap **Save**. Nothing is downloaded until you pick a
   topic.

A server that publishes its catalog on the web takes its address in step 3 instead, such as
`papers.example.org`. An address without `http://` or `https://` uses `https://`. The app warns
you when the address uses `http://`, since anyone on the network can then see which topics you
download.

Saving starts a refresh. Until a server is set, the feed says "Set up your server".

## Update from v7

Installing this version over v7, the Morph version, keeps your data:

- Paper IDs such as `2611.34776` become `arxiv:2611.34776` in your likes, reading progress, seen
  counts and feed page. Cached PDFs keep working.
- Your learned `tag:`, `cat:` and `author:` weights stay. The four `topic:INFERENCE`,
  `topic:TRAINING`, `topic:SAFETY` and `topic:OTHER` weights are dropped. Server topics replace
  them, and the same engagements already added to the tag, category and author weights of each
  paper.
- Every paper in the old library stays until the first refresh from your server. That refresh
  keeps the papers you liked, opened or have on the feed page. Liked papers still open their arXiv
  PDF.

## How it works

- **Refresh.** A refresh is one WorkManager job, and only that job runs it. Once a day, when there
  is a network, a daily job queues it. Saving Settings or tapping **Refresh** queues it too, and so
  does opening the app when no refresh has finished today. The daily job and the app launch change
  nothing while the refresh runs or waits to retry. While it runs, the Refresh button is off and
  the feed shows the step it is on. During backoff, the feed shows when the next attempt is due.
  **Retry now** replaces that pending attempt with a new refresh. Once an attempt is running, it
  continues. You can tap **Refresh** offline and see the network error. Each refresh records the
  server and topics it synced. While the app is open, it queues one more refresh when none is
  queued and your saved server or topics differ from that record, once for each server and topics
  you save. That way a save that lands as a refresh ends is still synced, and a refresh that
  cannot save its record, as on a full disk, is not queued again and again.
- **Sync.** The refresh downloads `v1/index.json`, then each day file of your topics whose
  `sha256` differs from the copy it holds. It checks each file's SHA-256 and merges the papers by
  ID. A paper in two topics keeps each topic's importance, tags and reason. If you change your
  topics while a refresh runs, the refresh syncs again before it ends. If a day file in the index
  is missing or has another hash, the server may have published in the meantime. The refresh then
  downloads the index once more and syncs again.
- **Errors.** A rate limit or server error is retried after the server's `Retry-After`, or after an
  exponential backoff, with random jitter. Each request has 60 s for its whole reply, and the
  refresh stops at 9 minutes. A network error, a timeout, or a day file that is still missing or
  mismatched after the second index makes the refresh partial. A partial refresh is retried up to 3
  times, 1, 2 and 4 minutes later, counted by that refresh's own tries. After the last try the feed
  says no retry is coming, and the daily refresh, the Refresh button or the next app launch starts
  a new refresh with retries of its own. A catalog of another schema, a missing catalog, a redirect
  or another client error fails the refresh, and the feed shows why. A topic list or day file that
  breaks the catalog format also fails the refresh, so a broken file never reads as an empty one.
  So does a topic list that lists a topic twice or a topic's day twice, or a day file whose list of
  papers is longer or shorter than the `count` the topic list gives it. A paper that breaks the
  format is skipped on its own, and the feed says how many papers it skipped.
- **Store.** `library.json` holds the papers and is written only by the refresh. `user.json`
  holds your server, topics, likes, reading progress and learned profile, and is written only by
  the app's screens. Writes to both files take one lock, so a feed page is always dealt from the
  library as it is saved. A paper leaves the library when its day files leave the server's index
  or you drop its topic, unless you liked or opened it or it is on the feed page. A refresh
  changes a topic only once it has every changed day file of that topic, so a topic whose day
  file fails keeps its papers and ratings as they were while the other topics update, and the
  feed names the topic and day that failed. A refresh that runs out of time still saves each topic
  it finished, replacing and dropping its day files as usual. A topic it did not finish only gains
  the day files it did not hold and changes none it holds, so a catalog too big for one try still
  lands over the retries. If a write fails, for example on a full disk, the app keeps the last
  saved state and shows that file's error. Each file's error stays on screen until you tap it,
  even after a later write saves, since that write does not bring back the change that failed.
  Up to 40 PDFs (400 MB) are kept, and the least recently opened go first, but never a PDF that
  is open in the reader. Downloads a killed app left half done are deleted at the next launch.
- **Rank.** Each paper's features are its topics, its tags in every topic, its source categories,
  up to four authors and its source, such as `topic:ml-systems`, `tag:kv cache`, `cat:cs.LG`,
  `author:Ada Lovelace` and `source:arxiv`. Reading, liking or skipping a paper adds points to each
  of its features:

  | Action | Points |
  | --- | --- |
  | Card left untouched when you turn the feed page | -5 |
  | Open | +75 |
  | Like | 50 + 4 per card shown since your last like |
  | Each newly viewed PDF page | +10, up to +100 per paper |
  | Reach the last page | +100 |
  | Not interested | -150 |

  A paper's score is `150 * (importance - 5) + sum of its feature weights - 20 * ageInDays`, where
  importance is the highest the server gave the paper in any of its topics. The server's importance
  leads at first, and your own weights take over after a couple dozen actions. The feed deals only
  papers rated in a topic you picked. Each card comes from the papers shown the fewest times, so a
  paper you have seen returns only after the unseen ones run out. Among those, it is the best score
  42% of the time, a score-weighted random pick 40% of the time, and a uniform random pick 18% of
  the time. The constants and their reasoning live in
  [`Ranking.kt`](app/src/main/java/dev/paperfeed/Ranking.kt).

The ranking follows the idea behind [xikipedia](https://github.com/rebane2001/xikipedia) by
rebane2001: engagement feeds weights on each item's categories, and the next item mixes the
best score, a weighted pick and random exploration. No xikipedia code is used.

## Reading

The feed has no scrolling or animation. Each card shows the importance, topics and tags, the
title and the reason (up to 3 lines each) and the first authors. The app measures the actual
cards and shows as many as fit, up to 4. On a very short screen it shows at least one card,
which may be cut off at the bottom. Cards that do not fit lead the next page without counting
as skipped. Buttons are never cut off. A row of buttons that does not fit wraps onto a second row.

**Read** opens the PDF one page at a time, cropped to the text so the margins do not shrink it,
and rendered at screen resolution. A paper with no open-access PDF shows **Open page** instead,
which opens its landing page in the browser and counts as opening it. Once the PDF is open, tap
the right or left third, or press a volume or page key, to turn the page; before that the volume
keys change the volume, and a key held down since then keeps changing it until you let go. A key
held while you leave a paper turns no pages in the next one. Tap the top of the screen for Back,
Like, Crop, "Open in…", which hands the PDF to NeoReader, and the page count. The buttons wrap to
a second row on a narrow screen. A PDF with no pages shows an error. Crop switches between pages
cropped to their ink and whole pages, for every paper. Cropping leaves out only a narrow strip in
the outer tenth of the page, such as arXiv's sideways stamp, so equation numbers and axis labels
stay.

## Build

The Gradle project is this folder. GitHub Actions (`.github/workflows/build.yml`) runs when
`client/`, `docs/examples/`, the workflow or the release script changes in a pull request or on
`main`, and on manual dispatch. It runs unit tests and the release script's tests. With signing
configured, runs on `main` outside pull requests also build and upload the signed APK without
the Gradle build cache. To publish a release, manually run the build workflow on `main` with **Publish a signed
APK as a GitHub release** selected. Start a fresh run for each release. Historical runs reuse
the workflow from their original commit when rerun, including the old automatic release step.
The workflow publishes `v<run number>` with
`.github/publish-release.sh`, one run at a time across the repo, and every
waiting run stays in the queue. The APK's versionCode is the run number, so the workflow keeps
its file name. A renamed workflow restarts the count, and its APK would not install over the
current one. The script finds the release even as a draft, uploads the APK while the release
lacks a non-empty one, publishes only then, and points latest at the newest published release
with an APK, so latest never moves backwards even when runs publish out of order. The release
list can show a release published seconds ago as a draft, so it checks each newer release by its
ID, reads latest from its own endpoint right before it decides, promotes a release only once it
reads as published with its APK, and finishes only when latest is this release or newer. A rerun
after a stop at any step finishes the job, and a failed lookup fails the run.
`.github/test-publish-release.sh` checks these cases against a fake `gh`.

The release signing key comes from the `KEYSTORE_BASE64`, `KEYSTORE_PASSWORD`, `KEY_ALIAS` and
`KEY_PASSWORD` repo secrets. They hold the only copy of the key. Replacing it means uninstalling
the app once.

Locally, run `./gradlew testDebugUnitTest assembleRelease` in this folder with JDK 17, the
Android SDK with NDK 27.1.12297006, and Go on the `PATH`. The `bindTunnel` task builds the
Tailcat tunnel in [`tunnel`](tunnel) with the Go toolchain and gomobile that its `go.mod` pins,
for arm64 and arm devices and x86_64 emulators. Run its tests, which carry real WireGuard traffic
over a relay on localhost, with `go test ./...` in `tunnel`. The unit tests read the example catalog in `../docs/examples`. Without the keystore
variables, the release APK is signed with the debug key. Debug builds install as
`dev.paperfeed.debug`, next to the release app. `./gradlew connectedDebugAndroidTest` runs the
reader, feed screen and refresh tests on a device or emulator. CI does not run them.

To try the app against the example catalog on an emulator, serve the examples and enter
`http://10.0.2.2:8000/` in Settings:

```sh
python3 -m http.server --directory docs/examples 8000
```
