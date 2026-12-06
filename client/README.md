# paper-feed client

An Android paper reader for e-ink devices such as the Boox Note Air. Each day it downloads the
papers a Paper Feed server rated for the topics you picked, and it ranks them on the device by
what you read, like and skip. The server is in [`../server`](../server), and the format they share
is [`docs/catalog-v1.md`](../docs/catalog-v1.md).

## Privacy

- Your likes, reading history, learned weights and topic list never leave the device. The app
  only downloads the catalog files of the topics you picked, with no account or device ID.
- The server operator can see which topic files your IP address downloads, as for any static
  website. With a pairing code, the server sees the tunnel instead of your address, and the relay
  in between sees both addresses but cannot read the requests. To reach the relay, the app
  downloads Tailcat's public relay list from `tailcat.dev`.
- A pairing code is the only key to its catalog. Keep it private.
- PDFs and web pages come straight from the links in the catalog, which point at the publisher.
  The app trusts those links, so use a server you run or trust.

## Install

Download `paper-feed.apk` from a [release](../../../releases) or the `paper-feed-catalog-apk`
artifact of a successful [main build](../../../actions/workflows/build.yml?query=branch%3Amain).
Unzip the artifact before opening the APK on the device. Every CI build has the same signing key
and a higher version code, so a newer APK installs over the old one and keeps your reading data.

## Set up

Pairing codes require a build with Tailcat support. Release v17 accepts only web addresses.

1. On the server, print its pairing code with `sudo cat /run/paperfeed-tailcat/code`, and copy
   the code to the device.
2. Tap **Settings** on the feed.
3. Paste the pairing code.
4. Tap **Load topics**.
5. Tap each topic you want to read, and tap **Save**.

A server that publishes its catalog on the web takes its address in step 3 instead, such as
`papers.example.org`. Avoid `http://`, since anyone on the network can then see which topics you
download.

Installing this version over v7, the Morph version, keeps your likes, reading progress and learned
weights.

## Read

**Read** opens a paper's PDF one page at a time, cropped to its text. Tap the right or left third
of the screen, or press a volume or page key, to turn the page. Tap the top of the screen for
Back, Like, Crop and **Open in…**, which hands the PDF to another reader such as NeoReader.

The ranking follows the idea behind [xikipedia](https://github.com/rebane2001/xikipedia) by
rebane2001: engagement feeds weights on each item's categories, and the next item mixes the best
score, a weighted pick and random exploration. No xikipedia code is used.

## Build

Run `./gradlew testDebugUnitTest assembleRelease` in this folder with JDK 17, the Android SDK and
the NDK version that `app/build.gradle.kts` names, and Go on the `PATH` to build the Tailcat
tunnel in [`tunnel`](tunnel). Run the tunnel's own tests with `go test ./...` in `tunnel`.
`./gradlew connectedDebugAndroidTest` runs the reader, feed screen and refresh tests on a device or
emulator. CI does not run them.

To try the app against the example catalog on an emulator, serve the examples and enter
`http://10.0.2.2:8000/` in Settings:

```sh
python3 -m http.server --directory docs/examples 8000
```

To publish a release, run the build workflow on `main` by hand with **Publish a signed APK as a
GitHub release** selected. Start a fresh run for each release. A rerun of an old run uses the
workflow from its original commit, including the old automatic release step.

The release signing key comes from the `KEYSTORE_BASE64`, `KEYSTORE_PASSWORD`, `KEY_ALIAS` and
`KEY_PASSWORD` repo secrets. They hold the only copy of the key. Replacing it means uninstalling
the app once.
