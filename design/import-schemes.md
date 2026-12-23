# Import schemes

**A scheme is served by a compiled-in importer, by a library plugin, or by a
plugin a package declares** -- `gen.scheme(name="pc", @generate(out, importPath) { … })` at the root of a file (`lib/x/gen/scheme.sngl`). The
directive is recorded in pass1, checked in pass2 and taken off the package
body onto `ir.Package.Schemes` (`internal/checker/schemes.go`), so it is never
rendered; written anywhere else it is an error. The first two are *built in*,
and a plugin may not take one's name: a scheme is a dispatch key every import
of the build shares, not a name in scope. A library plugin lives at
`lib/x/scheme/<name>` and needs no import -- the layout is the registration.

**A package resolves what its own import closure declares, in two phases.**
pass1 registers every import before any declaration, and one whose scheme
nothing built in serves is deferred (`deferImport`); once the rest have
resolved, each deferred import resolves against the schemes the imported
packages declare and reach (`resolveDeferredImports`), round after round,
since what a plugin generates may declare another. So where the plugin's
import is written -- below its use, in another file, in a library the package
imports -- does not matter, while a sibling package reaching neither cannot
use it. What is left is reported once the package's own schemes are known: one
it declares itself ("a plugin may not use a scheme it declares"), or one
nothing serves. Two plugins in a closure declaring one name are an error at
the import that brings the second. A cycle of plugins is a directory import
cycle, reported where it closes, and the scheme it left waiting is not
reported again. No registry outlives a check: the schemes hang off the IR, the
library plugins loaded off the check's `libCache`. An import left
unresolved is bound, so a use of its alias is no undefined name, and a
`match` on a call through it checks no arm's bare name against a type the
call never had: the import's error is reported last, and a directory's
check printed the arm's `undefined: failed` ahead of it
(`cmd/sngl/testdata/error_match_unresolved_import.txt`).

**The handler runs in the interpreter, through the build host**
(`internal/plugin`, reached through `build.Resolver.GenerateScheme`; a
resolver that is not a `checker.SchemeRunner` resolves no plugin scheme). Its
calls are gated by the plugin's origin -- a library plugin is trusted -- and
recorded, `out.file(name)` opens one `.sngl` file of the package and records
nothing, and a raise that leaves the handler is the import's error. The
output is checked as a package with no directory, so it may not import by
path, and is stored as `sngl.scheme` (see *Performance*). Fixtures:
`cmd/sngl/testdata/scheme_order.txt`, `scheme_errors.txt`,
`scheme_store.txt`, `c_pkgconfig.txt`, and `testdata/c_link.txtar`.

**`out.note(message)` is a warning at the import** -- what a handler left
out, a name it changed -- given on every check, a replay from the store
included: the notes are stored ahead of the files (`// sngl:note`), and
`SchemeRunner.GenerateScheme` hands them back beside the documents. A failing
check prints its warnings before its error (`build.Check`), since a note is
usually why a read of the package fails.

**A handler's relative read inside the project goes through the project's
FS** (`Host.ReadThrough`, from `Resolver.FS`): on disk that is an `os.Root`,
so a symlink out of the project is refused where it is opened, and the file
is recorded at its place under the import root; in memory -- the golden
harness's `MapFS` -- nothing is recorded and the output is not stored, since
no store could read the file again.

**What a SNGL-writing scheme's package declares is the program's own**
(`lower.userPackages`): its structs are declared and its functions emitted
like a directory package's, `sngl:` and a native scheme's package excepted.

**`c:` declares nothing a program calls.** `c:pkg:<library>/<header>` asks
pkg-config for flags and includes `<header>`; anything else is a header
included as written. A header's name holding a control character, or the
`"` or `>` that would close its `#include`, is refused at the import
(`headerFault`). What it writes is one `c.link`, and the program declares
each function with `#[c.native]` -- GTK's headers take a C parser minutes, which
is why the Go importer that parsed them went rather than moved. A `#[c.native]`
call returning an int or a float is converted back to SNGL's at the call, as
its arguments are to C's (`codegen.CInterop`'s `CCall`). The link names the
library the header belongs to, the first `-l` pkg-config gives, for a
language that opens a shared library at run time rather than linking one.

## `go:` on android

**android reaches a `go:` import through golib.aar, with JSON between the
two sides** (`codegen/platform/android/gobridge.go`). gomobile binds no slice
but `[]byte`, no map and no struct of another package, which leaves out the
`[]Item` a Go facade returns, so the bridge does not ask it to: every Go
function the program calls gets one exported wrapper in golib,
`func Bridge<Pkg><Func>(args string) (string, error)`, and the Kotlin side
gets an `object <pkg>` holding a `@Serializable` data class per struct the
package declares and a function per call. The objects are declared in
`<app>.gobridge` (`gobridge/SnglGo.kt`) and MainScreen.kt imports each:
declared in `<app>`, a Go package named `ui` is the class `<app>.ui`, which
the theme's package `<app>.ui.theme` conflicts with. A struct's zero is its
constructor, every field defaulted, where Go wrote `null`. `store.Todo` and `store.Load()` are
then spelled in Kotlin as Go spells them, which is what the Kotlin backend
already wrote for a foreign type; a call to an imported function, which it
used to write bare and which named nothing, is now `Foreign.Name` too
(`codegen.IsGoImported`). Before the bridge the program compiled, and
the Kotlin did not.

**Fields cross by their Go names, not by the package's json tags.** The
Kotlin side was generated from the field names (`@SerialName` the Go name
over the SNGL one), and a tag describes the package's own wire format. So
golib carries its own encoder rather than encoding/json's rules
(`codegen/platform/android/golibrt`, a tested Go file whose source is copied
into each `golib/bridge.go`, since golib is a module of its own and cannot
require sngl). Its `snglCall` decodes each argument by reflection into the
parameter's own type -- an `int32`, a named string, which SNGL's `int` and
`string` do not record -- supplies a leading `context.Context`, and hands a
trailing `error` back as the error, which gomobile throws in Kotlin, where a
`fails` native's exception is already a raise. Go writes `null` for a nil
slice or pointer; Kotlin decodes with `coerceInputValues` and an `?: zero` at
the call, as SNGL has no nil.

**A Go struct is a record: `@Immutable`, its fields `val`s, and a write to
one rebuilds it.** Compose may skip a composable whose arguments are stable
and did not change, and a data class of `var`s is neither, so each record is
declared `@Immutable` (`androidx.compose.runtime.Immutable`, above
`@Serializable`). That promise holds only if nothing writes a field in place,
so nothing can: a write whose field path passes through a record
(`isBridgeRecordPath` in the Kotlin backend, the record found by
`codegen.IsGoImportedStruct`: one of a `go:` import's `NativeImport.Structs`,
which `collectGoBridge` declares)
goes through `rebuildStructPath`, as a write to a state-held struct of the
program's own does -- `state.top = state.top.copy(todo = state.top.todo.copy(done = true))`, an element of a list set to its copy, a
list in a field rebuilt with `.toMutableList().also { … }`, a local reassigned
(`testdata/android_go_bridge_writes.txtar`). Before, a checkbox bound to a
record's field in a state list wrote it in place and only the effect's dirty
flag made the view recompose, and a push to a list in a record's field did
not compile (`List` has no `add`). A list on the path -- an element of a
record's list, of a list of lists -- is rebuilt too, and every level above it
(`innerList`): `for var &item = box.items` bound to a checkbox wrote
`state.box.items[i].done = on`, which kotlinc refused. A component's list
member stops the path: `c.rows` in a test is the component's state, a
`SnapshotStateList` whose element is set in place, `c.rows[1] = c.rows[1].copy(n = 5)`, and the component above it is no data class to
rebuild; taken for a record's list, the path went on to `c = c.copy(…)`,
which kotlinc refused (`testrunner_writes_test.go`). The root of the path is
a state var, an element of a state or local list, a local, or a two-way prop
a caller binds: a component built at run time takes that prop as a parameter
and reports the rebuilt record through its binding,
`onTodo?.invoke(todo.copy(done = true))`, as a write of the whole prop is
reported. Any other parameter is a `val` the rebuilt record cannot be handed
back through, and so is a loop's value, which a component inlined under
`for var x` writes when it writes its prop's field; a write through either is
declined (`declineParamWrites`,
`cmd/sngl/testdata/android_go_import_refused.txt`). A struct of another Go
package held in an imported struct's field never crosses, even where the
program imports that package too: the importer makes the field unusable, so
no write reaches it, and a call returning its holder is refused. The program's own structs are not annotated, and a scalar field of a
local's own struct is still written in place.

**What the bridge cannot carry is refused at the call**: a datetime or a
duration, which kotlinx.serialization and encoding/json do not agree on, and a
Go variable, which is no function to bind
(`cmd/sngl/testdata/android_go_import_refused.txt`). Two imports of one Go
package name are refused too, since each is one Kotlin object.

**golib's go.mod requires the program's module at no version, and the build
adds the replace** (`internal/golib`): a generated file cannot know where the
program is, the build finds it the way every temporary module sngl builds
does (`codegen.HostGoModReplaces`), and gets `golang.org/x/mobile/bind`, which
gomobile binds through. A golib means the serialization plugin, which a nav
stack's routes already wanted (`scaffoldData.HasSerialization`), and no
particular build: the gradle-free one writes the bridge's Kotlin at its root
as `SnglGo.kt`, since it compiles the `.kt` files it finds there
(`cmd/sngl/testdata/build_android_go_import_gradle_free.txt`). gomobile still
runs javac, so that build wants a JDK where one without a `go:` import wants
none.
`testdata/android_go_import_bridge.txtar` imports `testdata/gostore`: a golden
resolves a `go:` import against this module, and golib cannot import an
`internal/` package of it.

**A `go:` package gomobile can bind is bound beside golib**, so a Kotlin
file of the program's can name its types and implement its interfaces:
`golib/bind` lists them (`boundGoPackages`), `golib.Bind` hands each to
gomobile, and everything lands under the Java package `go`
(`golib.JavaPackage`) -- `go.auth.Store`, `go.golib.Golib` -- so a bound
package named `ui` does not collide with the app's. The importer says which
(`NativeImport.BindRefusal`), restating gobind's rule that an export of types
it expresses returns one value and an optional error: `strings` is left out
for `strings.Cut`, and the bridge calls it all the same
(`testdata/android_go_bind.txtar`).

**Nobody installs gomobile** (`internal/gotool`). It is the host module's
`tool`, else the x/mobile its go.mod requires, else the one on PATH, else
fetched `@latest`, built into sngl's cache, never the user's GOBIN. The
go.mod is parsed once per build, for the tools and golib's replaces both; a
tool's version is the require that comes with it, so a version no replace
points elsewhere is built once and found again with no go command (`go tool -n` would load the module graph every build). PATH is searched only when the
go.mod names neither, and `@latest` is asked again after a day. gomobile
runs gobind from PATH, so gobind, found the same way, goes first on it, and
golib's tool directive pins the host's x/mobile where it has one.

## The `kotlin:` scheme

**A Kotlin file of the project's is a package of what it declares, each
declaration carrying the file** (`lib/x/scheme/kotlin`). The handler reads
the file through the project (`gen.lines`, so it is recorded) and hands the
text to `kotlin.generate`, which android answers
(`codegen/platform/android/ktimport.go`): it compiles the file with the
kotlinc the android build fetches -- the native one where there is a build
of it -- against the Android platform and the app's libraries, and reads the
declarations out of the class files kotlinc writes (`internal/ktmeta`), the
`@kotlin.Metadata` protobuf, so no JVM runs. kotlinc 2.1 no longer dumps
declarations (`-Xdump-declarations-to` is gone on both frontends), and
`kotlin-reflect` reads the same metadata only inside a JVM.

**An import writes plain SNGL, so every link it makes is one SNGL can
write**: each declaration is `#[kt.native]` with `#[kt.source]` naming the
file, and the mark, not the import, carries the file into a build -- a
build that reaches none of the file's declarations ships nothing
(`testdata/kotlin_import.txtar`). A generated package has no directory, so
it reads a file its declarations name through the importer's FS
(`checkSchemePackage`). The output records the compiler
(`android.kotlinc`, a setting) beside the file, so a new toolchain writes it
again (`cmd/sngl/testdata/kotlin_import_store.txt`). What SNGL cannot spell
yet -- a suspend function, a property, a type the file does not declare, a
second constructor -- is left out with a note (`TestKotlinBindings`).

A Kotlin file that names a bound Go package's types (`go.auth.Store`) does
not compile here: kotlinc would need gobind's Java for the program's
`go:` packages, which the handler is not told of. Such a file is carried by
`#[kt.source]` written by hand, beside `#[kt.native]`.

**The library never imports through a scheme**, for its speed and its
reliability: `sngl:platform/android` declares the Kotlin it binds
(`android.Context`) by hand.

## The `maven:` scheme

**An Android library is a package of one component, `library`, holding its
whole closure and what the closure's manifests declare**
(`lib/x/scheme/maven`). The handler hands the import's path to
`maven.generate`, which android answers
(`codegen/platform/android/mavenimport.go`): `mavenresolve.ResolveProject`
resolves the coordinate with the default combo's roots under its BOM, as
Gradle would, and gives what that adds to the combo's own table; each is an
`android.library` node with the hash of its file, the import's own first
(`sha256="none"` where the coordinate publishes no file); and each AAR among
them is fetched and its manifest read (`mavenpkg.Read`) into the nodes of
`sngl:platform/android/manifest`, each `from` its library and in the portal of
its level (`mavenpkg.Portal`), which `Pin` looks through: the tag says the level
too, so a package written before there were portals has the same pin. `mavenpkg.Package`
writes the text, the emitter the toolchain's own table is generated through,
so the text does not depend on the order anything was found in
(`TestMavenPackageIsStable`), and what pins an import is a hash of what it
declares (`mavenpkg.Pin`, below). What a manifest
holds that the nodes cannot say is a note at the import. The program writes
the import and renders `library()` where it uses the library; nothing reads
an AAR at build time, and the build's own rules -- the highest version of a
module, a declaration written only where its library is built with, the
program's word over a library's -- are all the merging there is
(`testdata/android_maven_import.txtar`,
`cmd/sngl/testdata/android_maven_manifest.txt`).

**It is a library plugin and not a compiled-in network scheme** because it
generates SNGL rather than fetching it: it gets the store, `out.note`, a
`written` golden and recorded runs from what `kotlin:` already uses. The
package is stored behind the uri and one setting, `android.maven`: the
default combo's name, its BOM and a digest of its libraries. A handler sees
one import and no target, so the closure is always resolved against the
default combo, whichever one a build is built with, and a new table resolves
it again (`cmd/sngl/testdata/maven_import_store.txt`). An import whose
package is stored costs a check its parse and its check; the intrinsic does
not run.

**A host-call error from a handler in the `sngl:` tree is reported without the
handler's position**: the import, which the caller names, is where the failure
is, not a line of the library's source (`Runner.Generate` in
`internal/plugin/plugin.go`).

**`?jvm=true` puts `jvm=true` on the import's own node**, and is the only
parameter; another, a coordinate that is not three parts, a part that is not
letters, digits and `._+-` starting with a letter, digit or `_` (the rule
`selectLibraries` holds `android.library` to), and a `#` that is no SHA-256
are errors read before anything is asked of the network (`parseMavenURI`).
Each part is a directory of the path a file is fetched from and kept at, so
`g:../../../tmp/p/m:1` would otherwise read a file outside the cache as the
library's metadata. `mavenresolve` holds every module to the same rule before
it makes a path of one -- a root, and each dependency, constraint and
`available-at` fetched metadata names -- and a file's `name` and `url` in
module metadata to a bare file name (`checkCoord`,
`TestResolveRefusesAPath`).

**`#<sha256>` pins the import, and is held to what the import resolves to.**
The hash is `mavenpkg.Pin` of the generated package: the SHA-256 of what it
declares -- each library's coordinate, file hash and `jvm`, and each manifest
declaration's tag, the bools it writes (false among them: a bool written
false and one left out merge differently), the other props it says that are
not at their default, its `from` and its children -- in one canonical form, read back from the text by
parsing it. It was the SHA-256 of the formatted text, which moved with
`parser.Format`, the emitter's choice of what to write out and the header
comment, so a sngl upgrade made every pin in every project fail as though a
library had changed, and two people on two versions could not share one
(`TestPinIsOfWhatTheSourceSays`). The intrinsic compares after generating
(`pinnedMaven`), so a record or a store replay is held to the pin as a fresh
resolve is; the record's inputs stay the unpinned uri, so a pinned and an
unpinned import share one record. A different hash is an error naming both
and the toolchain setting (`resolves to X, and the import pins Y`): a library
under it moved, a repository served other bytes, or the import resolves under
another toolchain than the pin was written under. That last stays: the
closure is resolved under the default combo's BOM and is what it adds to the
combo's libraries, and what the toolchain's own table says of a library is
left out with it, so a new combo or a change to the generated manifest table
(`internal/androidtc/manifest_gen.go`) moves the pin of every import it
touches; `sngl pkg update` writes the new one. An import with no hash works
and says what to write, as a note at the import (`is not pinned: write #X after it`).

**`sngl pkg update` writes the hash.** It reads each `maven:` import from
every unit's parsed document, not through the capturing resolver, which sees
only the compiled-in schemes and never a plugin's. It resolves each distinct
path once (`android.MavenPin`) and rewrites the import statements in the files
under the working directory (`pinMavenImports`), changing nothing else in
them; a file outside it is reported and not written. It prints
`maven:<coord> pinned: <hash>` for an import it rewrote and
`maven:<coord> unchanged` otherwise. For `git:` and `http:` it still only
prints `new hash:` and writes nothing
(`cmd/sngl/testdata/maven_import_pin.txt`).

**The import fails whole.** A resolve, a fetch, a file that is not the one
resolved or a manifest that does not parse is one error at the import --
`nothing is stored for it and it cannot be resolved` -- and no package: a
closure short a library would build and fail at launch
(`TestMavenPackageFailsWhole`).

**The network is Google's Maven repository and Maven Central
(`mavenresolve.Repos`), asked without `--allow-net`**, as the toolchain
downloads are: an intrinsic is the compiler's own code, and the two hosts
are the ones a gradle-free build already fetches its libraries from. Each
metadata file read is kept under the user's cache (`mavenresolve.CacheDir`),
written aside and renamed so a file cut short is never read back (`keep`),
and each AAR where the build looks for it (`locateLib`), checked against the
hash the metadata gave, so the build that follows fetches none of them
again. An AAR already there is checked too before its manifest is read, and
fetched again where it is not the file the hash names (`fetchMaven`,
`TestFetchMavenChecksAFileFound`): anything could have put it there. Only an AAR is fetched by the import; a jar is the build's to fetch.
`mavenresolve` remembers what it read in a map with no lock, so one import
resolves at a time (`mavenNetwork`). A check and the LSP run it now, not only
a tool run by hand, so a request is bounded by silence: thirty seconds with
nothing received, before the answer or partway through its body, is an error
(`stall`, `TestGetGivesUpOnASilentServer`), where a request with no bound
never returned on a network that accepts and says nothing, gave no
diagnostic, and held every later import of the process behind it. The bound
is not on the whole request, so a large file on a slow link arrives
(`TestGetLetsASlowBodyFinish`); an AAR is fetched by `downloadFile`, which
bounds silence the same way. A module that did not resolve is not asked for
again for a minute in one process (`metaFailed`,
`TestResolveRemembersAFailure`): an editor checks the file on every edit of
a version being typed. It is a minute and not for good because a network
comes back.

**An import whose path gives no name needs an alias**, where its package
declares anything to name: the default name is the path's last segment,
which for a coordinate is all of it. The checker says so for any plugin's
scheme once the package is checked, and not before, because a `c:` import,
whose package holds one `c.link`, is written without one
(`cmd/sngl/testdata/scheme_errors.txt`).

**Another target ignores it.** `android.library` and the manifest nodes
render nothing by declaration, so `passForeignPrimitive` lets them by on any
target and `passInlinePure` drops them: a gtk4 build of a file importing
`maven:` is the build it is without the import, rendered or not
(`cmd/sngl/testdata/maven_import_other_target.txt`). Before the importer a
hand-written `android.library` in a component two targets shared was
declined on the other target as a foreign primitive.

**Records.** A test's imports are answered from `testrun/maven/<n>`
(`android.MavenRecords`): a digest of the uri and the setting, and the
source and notes as JSON. See `design/testing.md`.

## The `openapi:` scheme

**`import pets "openapi:./petstore.yml"` writes a package from an OpenAPI 3
document**, YAML or JSON: a declaration per schema, a `…Call` function per
operation answering `async.Result`, a component over `async.query` per `GET`
(its `refresh` the query's, so a caller retries through its `#id`),
and `server`, a context defaulting to the spec's first server
(`lib/x/scheme/openapi`). The path is the project's own file, read through
the project; one outside it is refused before anything is read.

**Go reads the document and writes the package.** The SNGL handler reads
the file -- its lines joined once, since `s = s + line` in a loop copies the
string every time -- and
hands it to `openapi.generate` (`codegen/scheme/openapi`), which answers the
file, its source and the notes. `Parse` reads the document into a `Spec`,
every reference resolved, every name a SNGL identifier and every construct
with no declaration left out with a note; `Write` writes the source and
prints it through `parser.Format`, so it reads as `sngl fmt` writes it and a
mistake there is a parse error rather than a package saying something else.
An object is a struct, a string enum an enum, a property neither
required nor nullable, or nullable (`nullable: true`, `type: [T, 'null']`,
`oneOf: [$ref, {type: 'null'}]`) an option, an array a list,
`additionalProperties` of a schema a `map[string, V]`, `allOf` its parts'
fields merged, and an inline object or enum a declaration named for where it
stands. An integer is `int` whatever its format -- the sized ints mix with
nothing -- and a `date`/`date-time` string `time.date`/`time.datetime`. A
key that is no SNGL name is camelCased, carrying `#[json.identifier]`; a
query parameter likewise carries `#[http.identifier]` on a declared
`<Op>Query` struct, and the query is an anonymous literal where every name
is its own. Names collide into a `2` -- two differing only in their first
letter's case are one, since Go exports both -- a keyword takes a `_`, and a parameter
named like an adapter's own prop (`value`, `pending`, `failure`, `load`,
`fail`) or like `server` is renamed; each is a note.

**Left out, and said**: an `anyOf`, a `oneOf` that is not one schema or
null, a `discriminator` (a payload enum once sngl:json reads that layout), a
map of any value, an enum of anything but strings, a `$ref` outside the
document -- each leaves out the field reaching it, or the schema, and
whatever names that -- and a header or cookie parameter, a body that is not
JSON or a success with no JSON, which leave out the operation. A `GET` with a
list parameter keeps its function and has no adapter, since a list cannot be
an effect's key. A Swagger 2 or OpenAPI 4 document, and text that is not
YAML, are errors at the import.

**What the package composes** (`testdata/openapi_petstore.txtar`, its
`written` package shown in the archive): each function is
`_answered(http.get(…))` -- the package's one helper, the response where it
arrived with a 2xx status -- then `json.decode[T]` of its body. The
codec refuses a type parameter, so there is no generic `getJSON[T, Q]`: the
decode is written per operation. The URL is `"{server}…"` with each path
parameter escaped by `http.pathEscape`, so a provider of `server` around a
component reaches its request. The adapter's key is its one parameter, with
the function as `fetch`, or an anonymous struct of several with a lambda
spreading it back out; it renders nothing, so its family is `F`.

An importer believes the document, so where a published document disagrees
with its API's answers the correction belongs in the document: `examples/pokedex`
vendors a whole one and lists each correction in its README.

The runs are `cmd/sngl/testdata/openapi_runs.txt`, against the script
harness's server on all six targets; the refusals
`cmd/sngl/testdata/error_openapi_*.txt`, the renames `openapi_renamed.txt`
and the store `openapi_store.txt`.

## The `grpc:` scheme

**`import library "grpc:./library.proto"` writes a package from a `.proto`
file** (`lib/x/scheme/grpc`): a struct per message reached, an enum per
enum, a `…Call` function per unary method answering `async.Result`, a
component over `async.query` per method marked `idempotency_level = NO_SIDE_EFFECTS`, `server`, a context the program provides, and
`descriptor`, the file's `FileDescriptorSet` as base64. The idempotency
option is the one thing a descriptor says that tells a read from a write,
which is why it, and not a naming convention, decides the component. The
path is read through the project as `openapi:`'s is.

**Go compiles the file and writes the package** (`codegen/scheme/grpc`),
with protocompile, so no build needs protoc. The handler reads the files:
the one named, and each it imports (`grpc.imports`), from the named file's
directory or else the import root, as `protoc -I <dir> -I .` would, so every
read is the handler's and recorded, and Go is handed them by the name each
import gives. A message from another file is written where one of the named
file's reaches it, as a well-known type is; the services are the named
file's alone. A message nested in
another is named after both, a field is its `json_name`, an enum member its
value's name with the enum's prefix off, and each carries the mark saying
what it is on the wire (`#[grpc.message]`, `#[grpc.field(number, kind)]`,
`#[grpc.value]`). A field with presence is an option, a oneof a payload
enum named after its message and itself, its first member `none` the oneof
unset and a member per field carrying it, numbered by `#[grpc.field]` on
the member; a struct field holding one is the oneof and takes no number of
its own. A oneof as an option per member would let a program build a
message setting two, which the wire has no form for. A field takes the SNGL type its wire width holds on every target: a signed 32-bit one an `int`, which is 32 bits on Kotlin, a `uint32` field a `uint32`, and a 64-bit one an `int64` or a `uint64`, with `#[grpc.field]`'s kind where the encoding is not the type's own (`sint32`, `fixed64`). Every field has proto3's zero as its default, and a well-known type
is a struct like any other. A map keyed by anything but a string and an
aliasing enum value are left out, with a note; a method whose request holds
a list or a map has no component, since a query's key is compared.

**A streaming method is a function over `grpc.stream`**, which sends each
request an `async.queue` is sent and hands each response to `each` as it
comes, answering how many came. A list could not be it: a call waits, so a
list is whole before the first response, and a method answering each message
is then never sent the next one its last answer asked for. The queue is a
number the runtime holds, as a lifetime is (`snglasync`, SnglCodec), so a
copy kept in a var and sent to from `each` or any handler is the one the call
reads; a pump reads it into the request body while the responses are read --
an `io.Pipe` under x/net's HTTP/2 in Go and the interpreter, a duplex OkHttp
body on android -- and closing it ends the requests. `each` runs where code
after a wait would -- the caller's goroutine in Go, the caller's coroutine in
Kotlin, which a reader on the IO dispatcher feeds through a channel -- so a
write to state from it is any handler's, and ending the lifetime from it ends
the call. Server streaming passes `async.queue.from([request])`, client
streaming is the same intrinsic answering one message, checked in SNGL, and a
unary call is snglgrpc's `Stream` with one request each way. A queue is only
read by a gRPC call, so a language that writes none refuses one too
(`refuseGRPC`). A streaming method has no component: a query answers one
value per key. The runs cover each kind, a failure after messages, a
lifetime ended from `each` against a stream that never ends, a request sent
only once the answer to the last has come, and a queue never closed whose
lifetime ends the call.

The runs are `cmd/sngl/testdata/grpc_runs.txt`, against the script
harness's server (`internal/testgrpc`, at `127.0.0.1:47820`), which reads
and writes with protobuf's own runtime so each encoding is checked against
the reference rather than against itself; the refusals
`error_grpc_import.txt`, and the edges `codegen/scheme/grpc/grpc_test.go`.

## The `sql:` scheme

**`import db "sql:./db/queries.sql"` writes a package from a file of
sqlc queries** (`lib/x/scheme/sql`): a struct per table, named in the
singular as sqlc names a model, an enum per enum, a `…Call` function per
query answering `async.Result`, a component over `async.query` per `:one` or
`:many`, `source`, a context naming the database, `schema`, the schema's
statements, and `create`, which runs them. sqlc's command already says which
query reads and which writes, so no convention decides the component.

**A query file says where its schema is, and the schema says its engine.**
`-- sngl:schema schema.sql`, a file, a directory or a pattern relative to
the query file, may be said more than once; `-- sngl:engine postgresql` is
said in a schema file, since several query files share one schema and the
engine is the database's, and a query file saying it overrides the
schema's. Every schema file naming one names the same, and none naming one
is SQLite. The directives become the sqlc configuration the yaml form
writes by hand (`directives.go`): the query file's paths are known before
anything else is read, and its engine only once the schema's files are, so
`sql.configFor` answers the files to read and `sql.generate` the engine. A
sqlc configuration, `sql:./db/sqlc.yaml`, declaring one package, is read as
well.

**sqlc analyses, linked, and nothing else of it runs.** The issue's
alternative was its Go output through the `go:` importer, which pins `sql:`
to Go; its analysis is what a codegen plugin is handed, the
`GenerateRequest`, and is the same for every language. sqlc keeps it in
`internal/`, and its one public entry, `pkg/cli.Run`, writes its errors to
standard error, so `github.com/sngl-lang/sqlc` adds `pkg/analyze` and
nothing else: the request per package, schema and query errors as values,
and each schema file as sqlc reads it, its down migration left out. Linking
`pkg/analyze` rather than the CLI keeps cobra, the wasm plugin runner and
the cloud client out of sngl. PostgreSQL's parser is pg_query, which is
cgo, or wazero where cgo is off.

**The handler reads, Go analyses** (`codegen/scheme/sql`). The handler
reads the file, asks `sql.inputs` what it names -- each joined to the
file's directory, so a path is refused as outside the project where it
lands outside it, not where it is written with `..` -- and reads each file
through the project, a directory's `.sql` files and a pattern's by
`gen.files`, so every read is recorded; `sql.generate` writes them to a
temporary directory at their places under the import root, since sqlc's
compiler reads paths, and runs the analysis there. A configuration declares one package, for `sqlite`,
`postgresql` or `mysql`, refused otherwise before sqlc runs.

**A row is a struct, and its type says what the wire holds.** A query
answering every column of one table in order is that table's struct, one
answering one column that column's value through a struct of one field,
and any other `<Query>Row`. A column that may be null is an option. A type
takes the SQL type's width on every target: PostgreSQL's `integer` an `int`,
`bigint` an `int64`, SQLite's `INTEGER` an `int64` since SQLite's are, a
`date` or `timestamp` a `time.date` or `time.datetime`, MySQL's
`tinyint(1)` a `bool`, and `uuid`, `json` and the rest a string. An exact
`numeric` or `decimal` has no SNGL number to hold every digit, and a float or a
string would each change what the column means unsaid, so it is left out with
a note naming the cast the query can write instead (`exactDecimal`); SQLite's
`NUMERIC` is a float, since SQLite stores one as a real. An array, a
`sqlc.slice`, a type with none and a `:copyfrom` or `:batch…` query leave the
query out, with a note. A read decodes its rows through the
package's two generic helpers, `_rows` and `_one`, copied per row type
where a target writes no type parameter. A `:one` answers an option of its
row, null where there is none, as no row is an answer rather than a failure.

**A connection is a context, beside the source.** Every statement goes
through the package's `_query` or `_exec`, which hand it to the `connection`
context's `sql.Connection` where one is provided and to `sql.query` or
`sql.exec` at `source` where none is. A host that already holds the database
open -- a SQLite file it writes through a SQLite of its own, which a second
copy in one process would not see the locks of -- provides its connection
around the subtree that queries, and each package's is provided apart, so a
program reaching several databases its own way needs no registry naming
them. A context is narrowed only as a parameter, so `_query` passes it to
`_queryThrough`. `Connection`'s fields are functions an async one flows
into, and the library is frozen before a program fills them, so their color
is the program's points-to's alone: `codegen.CommonAnalysis.AsyncFields`
names them, and android declares each `suspend`. The run is
`testConnection` in `cmd/sngl/testdata/sql_runs.txt`.

**A component is a read's alone.** sqlc's `:one` says how many rows come
back, not whether the statement writes, and an INSERT … RETURNING is one:
mounted, its component would insert, and again on every change of key. So a
statement gets one only where its first word reads (`onlyReads`: SELECT,
VALUES, or a WITH holding no write), and only where every parameter can key
a query: a date or a time is held by each target its own way, so compares
alike on none (`ir.RebuildIncomparable`). A `:one`'s component holds the
row's option as its value, not an option of one -- Kotlin has no `T??` --
writing it from `@load`.

**`schema` is split by SNGL, not by sqlc's parser**, which leaves out a
statement it does not model -- SQLite's trigger and index -- that the
database still needs. A semicolon ends a statement outside a quote, a
comment, PostgreSQL's dollar quoting and a `BEGIN … END` or `CASE … END`
block (`split.go`); a transaction's `BEGIN` opens none.

The runs are `cmd/sngl/testdata/sql_runs.txt`, against SQLite on the
interpreter, the three Go platforms and android, and `sql_postgresql_runs.txt`
and `sql_mysql_runs.txt` against the servers the script harness starts
(`internal/testsql`, the `sqlserver` command) on the interpreter and the Go
platforms. Those start from the binaries on PATH, so a host without them --
CI -- replays the Go runs from their records and skips the interpreter's,
guarded by `[postgresql]` and `[mysql]`. The refusals
`error_sql_import.txt` and `error_sql_target.txt`; the edges -- each
engine's types, the notes, the split, the directives --
`codegen/scheme/sql/sql_test.go`;
and `examples/bookshelf`.
