# Android manifest, resources and the rest of the APK as nodes (#342)

The plan and state of this branch. Delete this file in the commit that finishes the work; what outlives it goes to `docs/reference/specification.md` and `design/`.

## The rule

**A node says what goes in the app; a macro on a func is the func-side form of one flat node.** Both write the same entry, and equal entries merge. Rendered (or reached, for a func) is in the APK, as `android.library` is. A mark's arguments are strings, consts, enum members and funcs. A component is a type and cannot be one, so there is no `#[android.needs(component)]`.

## Packages

| Package                          | Holds                                                            |
|----------------------------------|------------------------------------------------------------------|
| `sngl:platform/android/xml`      | `xml.element(tag, attrs)`, one raw node                          |
| `sngl:platform/android/manifest` | typed manifest nodes and the portals they stand in               |
| `sngl:platform/android/res`      | files and values under `res/`                                    |
| `sngl:platform/android/apk`      | assets and native libraries                                      |
| `sngl:platform/android`          | activities, receivers, intents, permissions, built on the others |

## Portals

A portal stands anywhere in a tree and lifts what it holds to its level, so a third party's component declares what it needs beside its view.

- `manifest.root`: `<manifest>` (permissions, features, queries)
- `manifest.application(attrs=…)`: `<application>`
- `manifest.self(…)`: the entry of the **nearest** class component around it. A service rendered in an activity's window writes on the service.

Their children are typed by family, so a wrong parent is a check error at its line. `xml.element` fits any parent.

```sngl
component viewport ui.node {
    manifest.root {
        manifest.permission(name="android.permission.CAMERA")
        manifest.feature(name="android.hardware.camera", required=false)
    }
    preview()
}
```

## Which form each thing gets

| Thing                                    | Node                                        | Macro on a func         |
|------------------------------------------|---------------------------------------------|-------------------------|
| Permission                               | `manifest.permission`                       | `#[android.permission]` |
| Feature                                  | `manifest.feature`                          | `#[android.feature]`    |
| Package visibility                       | `manifest.queries`                          | `#[android.queries]`    |
| Resource file, font                      | `res.file`, `res.font`                      | `#[android.resource]`   |
| Asset                                    | `apk.asset`                                 | `#[android.asset]`      |
| Native library                           | `apk.nativeLib`                             | `#[android.nativeLib]`  |
| A library's service                      | `manifest.service`                          | `#[android.service]`    |
| XML resource, value, meta-data, provider | `res.xml`, `res.color`…, `manifest.…`       | none                    |
| Launcher, intent filter                  | `android.launcher`, `manifest.intentFilter` | none                    |
| Maven library                            | `android.library`                           | none                    |

`res.id("raw/beep")` is a resource's reference in code (`R.raw.beep`); a build declines one no reached node or macro defines.

`#[android.component(kind)]` says only what class a component is. `#[android.launcher]` and `#[android.intentFilter]` go, and so do the mark's manifest arguments and `android.app`'s `launchMode`, `configChanges` and `supportsPictureInPicture`.

A hand-written `android.activity` writes `android.launcher()` itself. `ui.app`, and an `android.app` with no activity of its own, add it.

## High level, in `sngl:platform/android`

- `android.activity(name=…, launchMode=…, …)`: a class per render, named by a const prop; `android.intent(#id)` follows the node.
- `android.receiver(name, actions, @receive(i))`: in the manifest, delivered with the app closed. A new class kind.
- `android.onBroadcast(action, @receive(i))`: registered at run time while mounted; in an `application`, for the process, where its handler reads no program state.
- `android.onIntent(action, @receive(i))`: the activity's `onCreate` and `onNewIntent`, with no filter.
- `android.onLink(scheme, host, @open(uri))`, `android.onShare(mimeType, @receive(i))`: `onIntent` and a filter.
- `android.withPermission(name)`: declares it, asks at run time, and shows its content once granted.

## App-wide options on `android.app`

`version` reaches the manifest (its writer hardcodes `1.0` and code `1`), `versionCode`, `allowBackup` (hardcoded true), `largeHeap`, and `without=[…]`, which refuses a contributed permission.

## Merging

- A permission's widest `maxSdk` wins: one node with none means always.
- A feature's `required=true` wins.
- The app's own node wins over an imported package's, as it does over a Maven library's.

## Steps

Each is fixtures first, then code, then `design/` and the spec.

- [X] 1. A wrapper's props reach a manifest node that stands outside any declaration (`handed.sngl` in `android_manifest_nodes.txt`).
- [X] 2. A `for` over a const list feeds a const prop of a component that only declares; a const map is a constant.
- [X] 3. A service's and an application's body may hold nodes that draw nothing.
- [X] 4. `manifest.self`; the nearest class. `cmd/sngl/testdata/android_manifest_self.txt`, a service inside an activity's window among them.
- [ ] 5. `manifest.root` and `manifest.application`, families, `xml.element`; `maven:` writes the portals and `mavenpkg.Pin` looks through them, so no pin moves.
- [ ] 6. `android.launcher` as a node; the marks and options above go.
- [ ] 7. Merge rules, `manifest.feature`, `manifest.queries` and their macros.
- [ ] 8. `res` and `res.id`; `Theme.App` and `colors.xml` move to it.
- [ ] 9. `apk.asset`, `apk.nativeLib` and their macros.
- [ ] 10. A class per render: `android.activity`'s props, `android.receiver`.
- [ ] 11. `onIntent`, `onLink`, `onShare`, `onBroadcast`, `withPermission`.
- [ ] 12. App-wide options.
- [ ] 13. Build `cog-feed-sngl` against the branch.

## Held to

`git.duckfam.us/jj-software/cog-feed-sngl` may have to be edited but has to stay expressible: its own activity with seven overrides and a layer around its window; a media service rendered inside that window; an `Application` that listens for charging for the process; a notification that sends the app its own intent; Kotlin naming `MainActivity` and `PlaybackService`; nine pinned `maven:` imports whose pins must not move.

## Not here

A compiled baseline profile from its `.txt`, the Compose stability config, root zip files (`META-INF/services`), and a func that brings a Maven library.
