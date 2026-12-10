# Fixture plan: HTML bundle upload and grouped link warnings

Status: plan only. No fixture file exists yet. Another agent writes the files from this plan.

Fixtures go in:

- `cli/tests/fixtures/bundle/<case-id>/` for feature 1 (upload one HTML file with its local files).
- `cli/tests/fixtures/warnings/<case-id>/` for feature 2 (link warnings grouped by file).

The plan has 25 cases: 18 in `bundle/` and 7 in `warnings/`. Each case is small. Each case has an exact file tree, exact file content, and the expected result.

## 1. Rules that the fixtures assume

I read `links.rs`, `checks.rs`, `upload.rs`, and `main.rs`. I ran the built `shelf check` on draft folders. Today's behaviour in this plan is confirmed, not guessed. The new rules are my decisions. Section 7 lists the ones to confirm.

### Words

- **Start page**: the `.html` or `.htm` file on the command line.
- **Root**: the folder of the start page.
- **Label**: the path of a file from the root, with `/`. The start page keeps its real name, for example `page.html`.
- **Bundle name**: the path in the upload. It is the label. The start page is the exception: its bundle name is `index.html`.

### Which links are read (same reader as today)

- **L1.** The reader takes `src` and `href` (any tag, any case of the name). It also takes `url(...)` in `<style>` blocks and in `.css` files. It reads nothing else.
- **L2.** These links are ignored (no warning, no file): empty, `#...`, `?...` only, `//host/...`, and any scheme (`https:`, `mailto:`, `tel:`, `javascript:`, `data:`). Links in comments and in `<script>` are ignored too.
- **Not read today (confirmed):** `srcset`, `poster`, `<object data>`, `<form action>`, `data-src`, `xlink:href`, `style="..."` attributes, `<meta content>`, and `@import "x.css"` with a bare string. `@import url(x.css)` is read.

### What the CLI does with a link

- **L3.** A link that starts with `/` gives the warning `root`. The CLI does not follow it.
- **L4.** For any other link: cut at the first `?` or `#`. Decode `%XX`. Resolve it from the folder of the file that holds the link. Remove `.` and `..`. Read `//` as one `/`. A link that ends in `/` (or is `.` or `..`) means `<folder>/index.html`.
- **L5.** If `..` goes above the root: warning `above`. Not followed.
- **L6.** If a segment starts with `.`: warning `dotfile`. If a segment is `node_modules` or `__MACOSX`: warning `skipdir`. If the file, or a folder on its path, is a symlink: warning `symlink`. Not followed. No fixture triggers two of these at once.
- **L7.** The file does not exist: warning `missing`. A file with the same name in a different case (in any segment): warning `case`. The message names the exact path. A folder link without `/` where `<folder>/index.html` is on the disk: warning `folder`. Not followed. The disk decides, not the link order.
- **L8.** Otherwise add the file to the bundle. If its extension is `html`, `htm`, or `css` (any case), read it too and go to L1 with that file as the holder. The CLI never reads other files (`.js`, `.json`, `.svg`, `.txt`, and so on).
- **L9.** The CLI reads each file once. It compares normal paths. A file that is linked many times is added once.
- **L10.** Back-link. A link resolves to the label of the start page, and the start page is not named `index.html`. Then add the start page a second time, under its label. The bundle holds both `index.html` and `page.html`. If the start page is `index.html`, there is no second copy.
- **L11.** A link resolves to `index.html`, and the start page is not named `index.html`:
  - A real `index.html` is in the root: **error** (upload the folder instead).
  - No real `index.html`: the link goes to the start page as packed. No warning. No new file.
- **L12.** One bad link gives one warning. Never two. The discovery step and the final link check must not both report the same link.

### Kind of upload

- **K1.** If the source is not `.html` or `.htm` (for example `.css`, `.txt`), or it is a folder, or `--only-file` is set: nothing changes from today.
- **K2.** The upload is a **folder** Site only if discovery added at least one file besides the start page. A second copy of the start page counts as a file. Otherwise the upload is a **one-file** Site, as today: kind `file`, files are `[<start name>]`, and the file is not renamed. Then every relative link gives the warning `outside` (today's text). A link that starts with `/` still gives `root`.

### Checks on the whole bundle

- **C1.** The secret check and the limits (bytes, files plus folders) count the bundle files only. They never count other files in the folder. The start page counts once, as `index.html` (twice with L10).
- **C2.** A bundle file with `#` or `?` in its name gives one name warning, with no line (as today for folders).

### Order of warnings and the display (feature 2)

- **O1.** The labels of the files are in bytewise order. Inside a file, the warnings are in the order of the links in the file. A warning names its file by label (the start page by its real name).
- **G1.** The CLI groups link warnings by label. Each group has a header with the label and the count. The CLI then shows the first N warnings (default N = 5). If the count is more than N, it adds the line `and K more`, where K = count - N.
- **G2.** `--verbose` shows all warnings of every group. No `and K more` line.
- **G3.** A file with no warnings has no header.
- **G4.** N is one constant. All fixtures assume N = 5.
- **G5.** A warning with no file and line (the `#` name warning) is not grouped. The CLI shows it as today.

## 2. Conventions for the fixture files

- **Line ends:** LF only. The repo has `* text=auto eol=lf`. Each text file ends with exactly one LF. Line numbers in this plan count from 1 in the file as written.
- **Placeholders:** a file listed under **Placeholders** holds the text `x` and one LF (2 bytes). Use the right extension. Only the extension counts.
- **Names:** no `?` and no `:` in any name (Windows). No two names that differ only in case. No trailing dot or space. No Windows device names (`con`, `nul`, `aux`, `prn`, `com1`...).
- **Git ignore:** `.gitignore` ignores `docs/`, `research/`, `.scratch/`, `.env`, `cli/target/`, `server/data/`. No fixture uses these names. After writing the files, run `git check-ignore -v <path>` for every fixture path. It must print nothing. A global ignore on the Owner's computer can hide `node_modules` or `__MACOSX`. If it does, add them with `git add -f`. The old fixture `tests/cmd/check/site.in/node_modules` is the precedent. Do not commit.
- **Run-time parts:** symlinks and secrets are never committed. Those cases say what the test builds at run time. The test first copies the fixture to a temp folder (`tempfile::TempDir`), then builds the parts there.
- **Do not use these as start files in the folder cases:** some folders have many start pages. The case says which start page each run uses.
- **Start page in the test:** the test passes the full path, for example `fixtures/bundle/basic/page.html`.

### How an expected result reads

```text
start:  the file on the command line (a path from the case folder)
kind:   folder | file
files:  the bundle names, in bytewise order (Rust Vec<String>::sort)
warn:   <label>:<line> | <link text> | <kind>      one line per warning
error:  none | <label>:<line> | <link text>         one line per error
```

- `warn*:` is a short form for many warnings of one kind. `x{1..6}.png` gives `x1.png` to `x6.png`, one per line, from the first line number up.
- `-` as the line means a warning with no line.
- A test checks `label`, `line`, and that the message holds the link text. It checks the kind only with these words that exist today:

| kind | today's message holds |
|---|---|
| `root` | `starts with "/"` |
| `missing` | `is not in the upload` |
| `case` | `the case is different` (and the exact path) |
| `folder` | `Add "/"` |
| `above` | `goes above the top of the Site` |
| `outside` | `goes outside this Site` |

- `dotfile`, `skipdir`, and `symlink` are new. The implementer writes the message. It must hold the link text. A test checks only `label`, `line`, and the link text.
- `name` is the `#` or `?` name warning. `secret` is the secret warning (`this looks like ...`).
- `U` after a case title: the upload test (`upload_tests.rs`, with the fake server) uses this case too. It sends `shelf upload <start> <path> --yes`. It checks that the archive entry names equal `files`, and that the Site kind equals `kind`.

## 3. Cases

| id | feature | what it tests |
|---|---|---|
| `bundle/basic` | 1 | normal page; `--only-file` |
| `bundle/nested-paths` | 1 | folders; `../`; `./`; links from CSS in a subfolder |
| `bundle/linked-pages` | 1 | `<a href>`; depth 3; `.htm`; PDF; orphan page |
| `bundle/iframe-and-media` | 1 | iframe, video, audio, track, embed; not-read `poster` and `data` |
| `bundle/cycles` | 1 | page cycle; CSS cycle; self link |
| `bundle/dup-and-query` | 1 | one file linked many ways; `?` and `#` cut |
| `bundle/link-back-to-start` | 1 | link back to the start page; links to `index.html` |
| `bundle/index-rules` | 1 | error for a link to a real top-level `index.html` |
| `bundle/one-file` | 1 | no local links; only bad links; `.txt` and `.css` start |
| `bundle/css-import` | 1 | `@import` forms; `<style>` block; `style=""` |
| `bundle/not-read` | 1 | `srcset`, `data-src`, `xlink:href`, JS, JSON, SVG, TXT |
| `bundle/odd-names` | 1 | `.HTM`, `.CSS`, spaces, `%20`, `%23`, `#` in a name |
| `bundle/folder-links` | 1 | `sub/` follows; `sub` and missing folders warn |
| `bundle/excluded-links` | 1 | above, root, dotfile, `node_modules`, `__MACOSX` |
| `bundle/symlinks` | 1 | symlink file, symlink folder (made at run time) |
| `bundle/wrong-case` | 1 | wrong-case names |
| `bundle/secret-in-js` | 1 | secret in a linked `.js` (made at run time) |
| `bundle/limits` | 1 | limits count the bundle only |
| `warnings/many-in-one-file` | 2 | 32 warnings in one file |
| `warnings/several-files` | 2 | four files, each with 2 to 4 |
| `warnings/boundary` | 2 | exactly 5 and exactly 6 |
| `warnings/mixed-kinds` | 2 | five kinds in one file, in a set order |
| `warnings/per-file-limit` | 2 | each file gets its own limit; CSS file |
| `warnings/one-file-many` | 2 | one-file Site with 8 warnings |
| `warnings/bundle-grouping` | 1+2 | groups for a bundle, start page label |

### Coverage of the request

| request | case |
|---|---|
| links from `src`, `href`, `url()` in `<style>` | `basic`, `css-import` |
| follows `.html`, `.htm`, `.css` recursively | `linked-pages`, `css-import`, `nested-paths` |
| JS not read; `<script>` and comment links ignored | `not-read`, `one-file` |
| packed as `index.html`; paths from the page folder | `basic`, `nested-paths` |
| warn only: above, root, missing, dotfile, `node_modules`, `__MACOSX`, symlink, wrong case | `excluded-links`, `symlinks`, `wrong-case`, `one-file` |
| external links ignored | `one-file` |
| `?` and `#` cut; `%20`; folder links | `dup-and-query`, `odd-names`, `folder-links` |
| cycles end; many links, one file | `cycles`, `dup-and-query` |
| no local links: one file | `one-file` |
| error for a link to a top-level `index.html` | `index-rules` |
| link back to the start page | `link-back-to-start` |
| limits and secrets for the whole bundle | `limits`, `secret-in-js` |
| `--only-file` | `basic` (run 2) |
| `@import`, `srcset`, `<link rel=stylesheet>`, favicon, `<a>`, `<iframe>`, `<video><source>`, `.HTM`, spaces, query | `css-import`, `not-read`, `basic`, `linked-pages`, `iframe-and-media`, `odd-names`, `dup-and-query` |
| feature 2: 30+ in one file, several files, 5 and 6, mixed kinds | the `warnings/` cases |

---

## 4. Bundle cases (feature 1)

### bundle/basic

**Tests:** a normal page with a favicon, a stylesheet, a script, and an image. A CSS file adds one more image. An unlinked file stays out. Run 2 uses `--only-file`. `U`

**Tree:**

```text
basic/
  page.html
  favicon.ico
  unlinked.png
  css/
    site.css
  img/
    bg.png
    logo.png
  js/
    app.js
```

**`page.html`**

```html
<!doctype html>
<html>
<head>
<link rel="icon" href="favicon.ico">
<link rel="stylesheet" href="css/site.css">
<script src="js/app.js"></script>
</head>
<body>
<img src="img/logo.png">
<a href="https://example.com/">External</a>
</body>
</html>
```

**`css/site.css`**

```css
body { background: url(../img/bg.png); }
```

**`js/app.js`**

```js
console.log("basic");
```

**Placeholders:** `favicon.ico`, `unlinked.png`, `img/bg.png`, `img/logo.png`

**Run 1: `shelf check page.html`**

```text
start:  page.html
kind:   folder
files:  css/site.css, favicon.ico, img/bg.png, img/logo.png, index.html, js/app.js
warn:   none
error:  none
```

The entry `index.html` has the same bytes as `page.html`. `page.html` is not in the bundle. `unlinked.png` is not in the bundle.

**Run 2: `shelf check page.html --only-file`**

```text
start:  page.html
kind:   file
files:  page.html
warn:   page.html:4 | favicon.ico | outside
warn:   page.html:5 | css/site.css | outside
warn:   page.html:6 | js/app.js | outside
warn:   page.html:9 | img/logo.png | outside
error:  none
```

The `https:` link on line 10 gives no warning.

---

### bundle/nested-paths

**Tests:** links in folders. `./`, `a/../b`, and `../` in a file in a subfolder. A CSS file in a subfolder: its `url()` starts from the CSS file, not from the page. A page that links to itself by a long path (it is read once).

**Tree:**

```text
nested-paths/
  page.html
  assets/
    css/
      main.css
      fonts/
        body.woff2
    img/
      hero.png
      icons/
        star.svg
  pages/
    team/
      about.html
      photo.png
      team.css
```

**`page.html`**

```html
<!doctype html>
<link rel="stylesheet" href="./assets/css/main.css">
<a href="pages/team/about.html">Team</a>
<img src="assets/img/../img/hero.png">
```

**`assets/css/main.css`**

```css
@font-face { src: url(fonts/body.woff2); }
.hero { background: url("../img/hero.png"); }
```

**`pages/team/about.html`**

```html
<link rel="stylesheet" href="team.css">
<img src="../../assets/img/icons/star.svg">
<a href="../../pages/team/about.html">This page</a>
```

**`pages/team/team.css`**

```css
.member { background: url(photo.png); }
```

**Placeholders:** `assets/css/fonts/body.woff2`, `assets/img/hero.png`, `assets/img/icons/star.svg`, `pages/team/photo.png`

**Run: `shelf check page.html`**

```text
start:  page.html
kind:   folder
files:  assets/css/fonts/body.woff2, assets/css/main.css, assets/img/hero.png, assets/img/icons/star.svg, index.html, pages/team/about.html, pages/team/photo.png, pages/team/team.css
warn:   none
error:  none
```

---

### bundle/linked-pages

**Tests:** `<a href>` to other pages, three levels deep. A `.htm` page. A linked PDF (it joins the bundle and is not read). A page that nobody links stays out, with its image.

**Tree:**

```text
linked-pages/
  page.html
  a.html
  b.html
  c.html
  legacy.htm
  orphan.html
  files/
    guide.pdf
  img/
    a.png
    c.png
    legacy.png
    orphan.png
```

**`page.html`**

```html
<a href="a.html">A</a>
<a href="legacy.htm">Legacy</a>
```

**`a.html`**

```html
<img src="img/a.png">
<a href="b.html">B</a>
<a href="files/guide.pdf">Guide</a>
```

**`b.html`**

```html
<a href="c.html">C</a>
```

**`c.html`**

```html
<img src="img/c.png">
```

**`legacy.htm`**

```html
<img src="img/legacy.png">
```

**`orphan.html`**

```html
<img src="img/orphan.png">
```

**Placeholders:** `files/guide.pdf`, `img/a.png`, `img/c.png`, `img/legacy.png`, `img/orphan.png`

**Run: `shelf check page.html`**

```text
start:  page.html
kind:   folder
files:  a.html, b.html, c.html, files/guide.pdf, img/a.png, img/c.png, img/legacy.png, index.html, legacy.htm
warn:   none
error:  none
```

Not in the bundle: `orphan.html`, `img/orphan.png`, `page.html`.

---

### bundle/iframe-and-media

**Tests:** `<iframe src>` (the framed page is read and its links are followed). `<video><source src>`, `<track src>`, `<audio src>`, `<embed src>`, and `<input type=image src>`. `poster` and `<object data>` are **not read today**. Their files exist, but they stay out. No warning for them.

**Tree:**

```text
iframe-and-media/
  page.html
  frames/
    inner.css
    inner.html
  img/
    button.png
    frame.png
  media/
    clip.mp4
    clip.vtt
    doc.pdf
    movie.swf
    notes.pdf
    poster.jpg
    song.mp3
```

**`page.html`**

```html
<!doctype html>
<iframe src="frames/inner.html"></iframe>
<video poster="media/poster.jpg" controls>
<source src="media/clip.mp4" type="video/mp4">
<track src="media/clip.vtt" kind="captions">
</video>
<audio src="media/song.mp3"></audio>
<embed src="media/movie.swf">
<object data="media/doc.pdf"></object>
<input type="image" src="img/button.png">
<a href="media/notes.pdf" download>Notes</a>
```

**`frames/inner.html`**

```html
<link rel="stylesheet" href="inner.css">
<img src="../img/frame.png">
```

**`frames/inner.css`**

```css
p { color: red; }
```

**Placeholders:** `img/button.png`, `img/frame.png`, `media/clip.mp4`, `media/clip.vtt`, `media/doc.pdf`, `media/movie.swf`, `media/notes.pdf`, `media/poster.jpg`, `media/song.mp3`

**Run: `shelf check page.html`**

```text
start:  page.html
kind:   folder
files:  frames/inner.css, frames/inner.html, img/button.png, img/frame.png, index.html, media/clip.mp4, media/clip.vtt, media/movie.swf, media/notes.pdf, media/song.mp3
warn:   none
error:  none
```

Not in the bundle (not read today): `media/poster.jpg`, `media/doc.pdf`.

---

### bundle/cycles

**Tests:** a page cycle (`a.html` and `b.html` link to each other, and `a.html` links to itself). A longer cycle through a subfolder. A CSS cycle (`one.css` and `two.css` import each other). A file that many files link is added once. The run must end. Use a 10-second time limit in the test.

**Tree:**

```text
cycles/
  page.html
  a.html
  b.html
  css/
    one.css
    two.css
  img/
    shared.png
    two.png
  sub/
    c.html
```

**`page.html`**

```html
<a href="a.html">A</a>
<link rel="stylesheet" href="css/one.css">
```

**`a.html`**

```html
<a href="b.html">B</a>
<a href="a.html">This page</a>
<img src="img/shared.png">
```

**`b.html`**

```html
<a href="a.html">A</a>
<a href="sub/c.html">C</a>
<img src="img/shared.png">
```

**`sub/c.html`**

```html
<a href="../b.html">B</a>
```

**`css/one.css`**

```css
@import url(two.css);
.a { background: url(../img/shared.png); }
```

**`css/two.css`**

```css
@import url(one.css);
.b { background: url(../img/two.png); }
```

**Placeholders:** `img/shared.png`, `img/two.png`

**Run: `shelf check page.html`**

```text
start:  page.html
kind:   folder
files:  a.html, b.html, css/one.css, css/two.css, img/shared.png, img/two.png, index.html, sub/c.html
warn:   none
error:  none
```

`page.html` is not in the bundle: no file links to it by name.

---

### bundle/dup-and-query

**Tests:** one file linked in many forms: `x`, `./x?v=1`, `x#top`, `img/../x`. Each file is in the bundle once. `?` and `#` are cut. A link with only `#top` or only `?page=2` is ignored.

**Tree:**

```text
dup-and-query/
  page.html
  style.css
  two.html
  img/
    a.png
```

**`page.html`**

```html
<!doctype html>
<link rel="stylesheet" href="style.css">
<link rel="stylesheet" href="./style.css?v=1">
<link rel="stylesheet" href="style.css#top">
<link rel="stylesheet" href="img/../style.css">
<img src="img/a.png?x=1">
<img src="img/a.png#frag">
<img src="img/a.png">
<a href="two.html?tab=1#intro">Two</a>
<a href="two.html">Two again</a>
<a href="#top">Top</a>
<a href="?page=2">Page 2</a>
```

**`two.html`**

```html
<link rel="stylesheet" href="style.css">
<img src="img/a.png">
```

**`style.css`**

```css
body { background: url(img/a.png); }
```

**Placeholders:** `img/a.png`

**Run: `shelf check page.html`**

```text
start:  page.html
kind:   folder
files:  img/a.png, index.html, style.css, two.html
warn:   none
error:  none
```

---

### bundle/link-back-to-start

**Tests:** the start page is added a second time (under its real name) when a file links back to it. There are five start pages in this folder. This folder has **no** `index.html`. `U` (run 1)

**Tree:**

```text
link-back-to-start/
  page.html
  other.html
  solo.html
  deep.html
  home-link.html
  home-only.html
  home.css
  sub/
    child.html
```

**`page.html`**

```html
<a href="other.html">Other</a>
```

**`other.html`**

```html
<a href="page.html">Back</a>
```

**`solo.html`**

```html
<a href="solo.html#top">Me</a>
```

**`deep.html`**

```html
<a href="sub/child.html">Child</a>
```

**`sub/child.html`**

```html
<a href="../deep.html">Up</a>
```

**`home-link.html`**

```html
<link rel="stylesheet" href="home.css">
<a href="index.html">Home</a>
<a href="./">Home too</a>
```

**`home.css`**

```css
p { color: red; }
```

**`home-only.html`**

```html
<a href="index.html">Home</a>
```

**Run 1: `shelf check page.html`** (another file links back by name)

```text
start:  page.html
kind:   folder
files:  index.html, other.html, page.html
warn:   none
error:  none
```

The entries `index.html` and `page.html` have the same bytes.

**Run 2: `shelf check solo.html`** (the page links to itself, with `#top`)

```text
start:  solo.html
kind:   folder
files:  index.html, solo.html
warn:   none
error:  none
```

**Run 3: `shelf check deep.html`** (the link back is `../deep.html` from a subfolder)

```text
start:  deep.html
kind:   folder
files:  deep.html, index.html, sub/child.html
warn:   none
error:  none
```

**Run 4: `shelf check home-link.html`** (links to `index.html` and `./`; there is no real `index.html`, so both go to the start page as packed; `home.css` makes the upload a folder)

```text
start:  home-link.html
kind:   folder
files:  home.css, index.html
warn:   none
error:  none
```

**Run 5: `shelf check home-only.html`** (the same link, but nothing is added, so the upload is one file)

```text
start:  home-only.html
kind:   file
files:  home-only.html
warn:   home-only.html:1 | index.html | outside
error:  none
```

---

### bundle/index-rules

**Tests:** this folder has a real `index.html`. A start page that is not `index.html` and links to it (directly, through another page, or with `./`) gives an error. Links to `sub/index.html` are fine. A start page named `index.html` is fine, also with a link back to itself. Five start pages.

**Tree:**

```text
index-rules/
  index.html
  about.html
  direct.html
  indirect.html
  via.html
  dot-slash.html
  sub-ok.html
  sub/
    index.html
```

**`index.html`**

```html
<a href="about.html">About</a>
```

**`about.html`**

```html
<a href="index.html">Home</a>
```

**`direct.html`**

```html
<a href="index.html">Home</a>
```

**`indirect.html`**

```html
<a href="via.html">Via</a>
```

**`via.html`**

```html
<a href="index.html">Home</a>
```

**`dot-slash.html`**

```html
<a href="./">Home</a>
```

**`sub-ok.html`**

```html
<a href="sub/">Sub</a>
<a href="sub/index.html">Sub again</a>
```

**`sub/index.html`**

```html
<p>sub</p>
```

**Run 1: `shelf check index.html`** (the start page is `index.html`; `about.html` links back to it; no second copy; no error)

```text
start:  index.html
kind:   folder
files:  about.html, index.html
warn:   none
error:  none
```

**Run 2: `shelf check direct.html`**

```text
start:  direct.html
error:  direct.html:1 | index.html
```

**Run 3: `shelf check indirect.html`** (the link is in a linked page)

```text
start:  indirect.html
error:  via.html:1 | index.html
```

**Run 4: `shelf check dot-slash.html`**

```text
start:  dot-slash.html
error:  dot-slash.html:1 | ./
```

**Run 5: `shelf check sub-ok.html`**

```text
start:  sub-ok.html
kind:   folder
files:  index.html, sub/index.html
warn:   none
error:  none
```

For runs 2 to 4: exactly one error. The message names the link and says to upload the folder. A test checks the error only. It does not check `kind`, `files`, or the warnings. `shelf check` ends with the exit code 1 and says `Fix the errors before the upload.`

---

### bundle/one-file

**Tests:** the upload stays one file, as today. A page with only external or ignored links. A page with only bad links (they give `outside`, not the folder kinds). A `.txt` file and a `.css` file as the start file: nothing is discovered. `U` (run 1)

**Tree:**

```text
one-file/
  external.html
  missing.html
  notes.txt
  site-only.css
  other.html
  img/
    photo.png
```

**`external.html`**

```html
<!doctype html>
<link rel="stylesheet" href="https://cdn.example.com/site.css">
<script src="//cdn.example.com/lib.js"></script>
<a href="mailto:me@example.com">Mail</a>
<a href="tel:+10000000000">Call</a>
<a href="javascript:void(0)">Run</a>
<img src="data:image/png;base64,AAAA">
<a href="#top">Top</a>
<a href="?page=2">Page 2</a>
<a href="">Empty</a>
<!-- <img src="img/photo.png"> -->
<script>document.write('<img src="img/photo.png">');</script>
<style>/* url(img/photo.png) */</style>
```

**`missing.html`**

```html
<img src="gone.png">
<img src="../up.png">
<img src="/root.png">
```

**`notes.txt`**

```text
<img src="img/photo.png">
<a href="other.html">Other</a>
```

**`site-only.css`**

```css
body { background: url(img/photo.png); }
```

**`other.html`**

```html
<p>other</p>
```

**Placeholders:** `img/photo.png`

**Run 1: `shelf check external.html`**

```text
start:  external.html
kind:   file
files:  external.html
warn:   none
error:  none
```

**Run 2: `shelf check missing.html`** (nothing is found, so one file)

```text
start:  missing.html
kind:   file
files:  missing.html
warn:   missing.html:1 | gone.png | outside
warn:   missing.html:2 | ../up.png | outside
warn:   missing.html:3 | /root.png | root
error:  none
```

**Run 3: `shelf check notes.txt`** (text that looks like HTML is not read)

```text
start:  notes.txt
kind:   file
files:  notes.txt
warn:   none
error:  none
```

**Run 4: `shelf check site-only.css`** (a CSS start file is not a bundle start; as today)

```text
start:  site-only.css
kind:   file
files:  site-only.css
warn:   site-only.css:1 | img/photo.png | outside
error:  none
```

---

### bundle/css-import

**Tests:** CSS imports. This is the **current behaviour**: `@import url(x.css)` and `@import url("x.css")` are read. `@import 'x.css'` and `@import "x.css" print` (a bare string) are **not seen**: the file stays out and there is no warning, also for a file that does not exist. Paths start from the CSS file that holds them. A CSS import chain three levels deep. A `<style>` block in the page. `style="..."` is not read. If the implementer starts to read bare-string imports later, change the expected result of this case.

**Tree:**

```text
css-import/
  page.html
  css/
    extra.css
    site.css
    parts/
      base.css
      print.css
      reset.css
      theme.css
  img/
    base.png
    extra.png
    inline.png
    logo.png
    page-bg.png
    reset-only.png
```

**`page.html`**

```html
<!doctype html>
<style>
@import url(css/extra.css);
body { background: url(img/page-bg.png); }
</style>
<link rel="stylesheet" href="css/site.css">
<div style="background: url(img/inline.png)"></div>
```

**`css/site.css`**

```css
@import url(parts/base.css);
@import url("parts/theme.css");
@import 'parts/reset.css';
@import "parts/print.css" print;
@import "parts/missing-bare.css";
.logo { background: url(../img/logo.png); }
```

**`css/extra.css`**

```css
.x { background: url(../img/extra.png); }
```

**`css/parts/base.css`**

```css
.b { background: url(../../img/base.png); }
```

**`css/parts/theme.css`**

```css
@import url(../extra.css);
```

**`css/parts/reset.css`**

```css
.r { background: url(../../img/reset-only.png); }
```

**`css/parts/print.css`**

```css
p { color: black; }
```

**Placeholders:** `img/base.png`, `img/extra.png`, `img/inline.png`, `img/logo.png`, `img/page-bg.png`, `img/reset-only.png`

**Run: `shelf check page.html`**

```text
start:  page.html
kind:   folder
files:  css/extra.css, css/parts/base.css, css/parts/theme.css, css/site.css, img/base.png, img/extra.png, img/logo.png, img/page-bg.png, index.html
warn:   none
error:  none
```

Not in the bundle: `css/parts/reset.css`, `css/parts/print.css`, `img/reset-only.png`, `img/inline.png`.

---

### bundle/not-read

**Tests:** things that are **not read today**. Each linked file that is not HTML or CSS joins the bundle, but its content is not read. The files named inside stay out. No warning for any of them, also for a missing file inside `srcset`. Notes:

- `srcset` (on `<img>` and `<source>`): not read. The plain `src` is read.
- `data-src`: not read. `xlink:href`: not read. `style="url(...)"`: not read.
- `.js`, `.json`, `.svg`, `.txt` files: linked and included, not read.

**Tree:**

```text
not-read/
  page.html
  notes.txt
  from-json.html
  from-txt.html
  img/
    from-js.png
    from-json.png
    from-svg.png
    from-txt.png
    inline.png
    lazy.png
    logo.svg
    p.jpg
    p.webp
    seen-2x.png
    seen-3x.png
    seen.png
    sprite.svg
  js/
    app.js
    mod.js
  meta/
    from-js.json
    info.json
```

**`page.html`**

```html
<!doctype html>
<img src="img/seen.png" srcset="img/seen-2x.png 2x, img/seen-3x.png 3x">
<picture>
<source srcset="img/p.webp" type="image/webp">
<img src="img/p.jpg">
</picture>
<img data-src="img/lazy.png" src="img/logo.svg">
<svg><use xlink:href="img/sprite.svg#a"></use></svg>
<div style="background: url(img/inline.png)"></div>
<script src="js/app.js"></script>
<a href="meta/info.json">Data</a>
<a href="notes.txt">Notes</a>
<img srcset="img/gone-2x.png 2x">
```

**`js/app.js`**

```js
// Links in JavaScript are not read.
fetch("meta/from-js.json");
import("./mod.js");
document.write('<img src="img/from-js.png">');
```

**`meta/info.json`**

```json
{"image": "img/from-json.png", "page": "from-json.html"}
```

**`img/logo.svg`**

```svg
<svg><image href="img/from-svg.png"/></svg>
```

**`notes.txt`**

```text
<img src="img/from-txt.png">
<a href="from-txt.html">Text link</a>
```

**Placeholders:** `from-json.html`, `from-txt.html`, `img/from-js.png`, `img/from-json.png`, `img/from-svg.png`, `img/from-txt.png`, `img/inline.png`, `img/lazy.png`, `img/p.jpg`, `img/p.webp`, `img/seen-2x.png`, `img/seen-3x.png`, `img/seen.png`, `img/sprite.svg`, `js/mod.js`, `meta/from-js.json`

**Run: `shelf check page.html`**

```text
start:  page.html
kind:   folder
files:  img/logo.svg, img/p.jpg, img/seen.png, index.html, js/app.js, meta/info.json, notes.txt
warn:   none
error:  none
```

Not in the bundle: `img/seen-2x.png`, `img/seen-3x.png`, `img/p.webp`, `img/lazy.png`, `img/sprite.svg`, `img/inline.png`, `img/from-js.png`, `img/from-json.png`, `img/from-svg.png`, `img/from-txt.png`, `from-json.html`, `from-txt.html`, `js/mod.js`, `meta/from-js.json`.

---

### bundle/odd-names

**Tests:** the start page is `PAGE.HTM` (upper-case extension). `Other.HTM` and `STYLE.CSS` are followed (the extension is compared in lower case). A space in a name, written as a plain space, as `%20`, and as `\ ` in CSS. `%23` is a `#` in a name. A plain `#` cuts the link, so it gives `missing`. A bundle file with `#` in its name gives the name warning. The start page is packed as `index.html` (no real `index.html` here).

**Tree:**

```text
odd-names/
  PAGE.HTM
  Other.HTM
  My Notes.html
  STYLE.CSS
  fonts/
    my font.woff2
  img/
    my photo.png
    photo#1.png
```

**`PAGE.HTM`**

```html
<!doctype html>
<link rel="stylesheet" href="STYLE.CSS">
<a href="Other.HTM">Other</a>
<a href="My%20Notes.html">Notes</a>
<img src="img/my photo.png">
<img src="img/photo%231.png">
<img src="img/photo#1.png">
```

**`STYLE.CSS`**

```css
@font-face { src: url("fonts/my font.woff2"); }
.a { background: url(img/my\ photo.png); }
```

**`Other.HTM`**

```html
<img src="img/my%20photo.png">
```

**`My Notes.html`**

```html
<p>Notes</p>
```

**Placeholders:** `fonts/my font.woff2`, `img/my photo.png`, `img/photo#1.png`

**Run: `shelf check PAGE.HTM`**

```text
start:  PAGE.HTM
kind:   folder
files:  My Notes.html, Other.HTM, STYLE.CSS, fonts/my font.woff2, img/my photo.png, img/photo#1.png, index.html
warn:   PAGE.HTM:7 | img/photo#1.png | missing
warn:   - | img/photo#1.png | name
error:  none
```

Line 7 gives `missing` because the CLI cuts the link at `#`, so the path is `img/photo`.

---

### bundle/folder-links

**Tests:** a link to `sub/` means `sub/index.html` and is followed. A folder with no `index.html` gives `missing`. A folder that does not exist gives `missing`. A link to a folder **without** `/` gives `folder` and is **not followed**, also when `<folder>/index.html` is on the disk and nobody else links it. A `./` link inside a folder page points to the page itself.

**Tree:**

```text
folder-links/
  page.html
  css/
    sub.css
  noindex/
    notes.txt
  other/
    index.html
  sub/
    index.html
```

**`page.html`**

```html
<!doctype html>
<a href="sub/">Sub</a>
<a href="noindex/">No index</a>
<a href="nodir/">No folder</a>
<a href="sub">Sub without slash</a>
<a href="other">Other without slash</a>
```

**`sub/index.html`**

```html
<link rel="stylesheet" href="../css/sub.css">
<a href="./">This folder</a>
```

**`css/sub.css`**

```css
p { color: red; }
```

**`other/index.html`**

```html
<p>other</p>
```

**Placeholders:** `noindex/notes.txt`

**Run: `shelf check page.html`**

```text
start:  page.html
kind:   folder
files:  css/sub.css, index.html, sub/index.html
warn:   page.html:3 | noindex/ | missing
warn:   page.html:4 | nodir/ | missing
warn:   page.html:5 | sub | folder
warn:   page.html:6 | other | folder
error:  none
```

Not in the bundle: `other/index.html`, `noindex/notes.txt`.

---

### bundle/excluded-links

**Tests:** links that the CLI does not follow. Each gives one warning. The target files exist on the disk (except the three links that go nowhere), so the test proves that the CLI does not add them. The start page is in the subfolder `site/`, so `outside.png` is above the root. `../site/ok.png` goes above the root and back, and it still gives `above` (on the server it is outside the Site).

**Tree:**

```text
excluded-links/
  outside.png
  site/
    page.html
    ok.png
    root-only.png
    .secret.txt
    .hidden/
      style.css
    __MACOSX/
      a.png
    node_modules/
      lib/
        lib.js
    sub/
      .draft.html
    vendor/
      node_modules/
        x.js
```

**`site/page.html`**

```html
<!doctype html>
<img src="ok.png">
<img src="../outside.png">
<img src="img/../../outside.png">
<img src="/root-only.png">
<link rel="stylesheet" href=".hidden/style.css">
<a href=".secret.txt">Secret</a>
<a href="sub/.draft.html">Draft</a>
<script src="node_modules/lib/lib.js"></script>
<script src="vendor/node_modules/x.js"></script>
<img src="__MACOSX/a.png">
<a href="../site/ok.png">Back in</a>
```

**Placeholders:** `outside.png`, `site/ok.png`, `site/root-only.png`, `site/.secret.txt`, `site/.hidden/style.css`, `site/__MACOSX/a.png`, `site/node_modules/lib/lib.js`, `site/sub/.draft.html`, `site/vendor/node_modules/x.js`

**Run: `shelf check site/page.html`**

```text
start:  site/page.html
kind:   folder
files:  index.html, ok.png
warn:   page.html:3 | ../outside.png | above
warn:   page.html:4 | img/../../outside.png | above
warn:   page.html:5 | /root-only.png | root
warn:   page.html:6 | .hidden/style.css | dotfile
warn:   page.html:7 | .secret.txt | dotfile
warn:   page.html:8 | sub/.draft.html | dotfile
warn:   page.html:9 | node_modules/lib/lib.js | skipdir
warn:   page.html:10 | vendor/node_modules/x.js | skipdir
warn:   page.html:11 | __MACOSX/a.png | skipdir
warn:   page.html:12 | ../site/ok.png | above
error:  none
```

The label is `page.html` (the path from the root `site/`).

---

### bundle/symlinks

**Tests:** the CLI does not follow a symlink to a file. It does not follow a link that goes through a symlinked folder. It does not read a symlinked page. **Risk for the Owner:** if the CLI followed a link, a file called `photo.png` that points to a private file would go on the web.

**Fixture files (committed):**

```text
symlinks/
  page.html
  ok.png
  from-page2.png
  real/
    a.png
    page2.html
```

**`page.html`**

```html
<!doctype html>
<img src="ok.png">
<img src="link.png">
<img src="linkdir/a.png">
<a href="linkpage.html">Page</a>
```

**`real/page2.html`**

```html
<img src="from-page2.png">
```

**Placeholders:** `ok.png`, `from-page2.png`, `real/a.png`

**Built at run time** (the test copies the case to a temp folder first, then makes these in the copy; never commit them):

| link | points to | made with |
|---|---|---|
| `link.png` | `ok.png` | file symlink |
| `linkdir` | `real` | folder symlink |
| `linkpage.html` | `real/page2.html` | file symlink |

On Windows use `symlink_file` and `symlink_dir`. If a symlink cannot be made (no Developer Mode), the test prints `skipped: cannot make a symlink on this computer` and returns. The test `skips_symlinks` in `checks.rs` does the same.

**Run: `shelf check page.html`** (in the temp copy)

```text
start:  page.html
kind:   folder
files:  index.html, ok.png
warn:   page.html:3 | link.png | symlink
warn:   page.html:4 | linkdir/a.png | symlink
warn:   page.html:5 | linkpage.html | symlink
error:  none
```

Not in the bundle: `from-page2.png` (the symlinked page is not read), `real/a.png`.

---

### bundle/wrong-case

**Tests:** a link with the wrong case gives `case` and the exact name. The wrong case can be in the file name, in a folder name, or in an extension. The file is **not** added, and a wrong-case page is **not** read. On Windows and macOS the file system finds the file anyway. The CLI must still warn: it compares the names in the folder, not only `exists()`. The result is the same on all systems. Line 6 is a correct link, so the upload is a folder (if every link were wrong, nothing would be found and the upload would be one file).

**Tree:**

```text
wrong-case/
  page.html
  about.html
  css/
    site.css
  img/
    from-about.png
    from-css.png
    photo.png
```

**`page.html`**

```html
<!doctype html>
<img src="img/Photo.png">
<img src="IMG/photo.png">
<a href="About.html">About</a>
<link rel="stylesheet" href="css/Site.CSS">
<img src="img/photo.png">
```

**`about.html`**

```html
<img src="img/from-about.png">
```

**`css/site.css`**

```css
.x { background: url(../img/from-css.png); }
```

**Placeholders:** `img/from-about.png`, `img/from-css.png`, `img/photo.png`

**Run: `shelf check page.html`**

```text
start:  page.html
kind:   folder
files:  img/photo.png, index.html
warn:   page.html:2 | img/Photo.png | case
warn:   page.html:3 | IMG/photo.png | case
warn:   page.html:4 | About.html | case
warn:   page.html:5 | css/Site.CSS | case
error:  none
```

The messages name `img/photo.png`, `img/photo.png`, `about.html`, and `css/site.css`. Not in the bundle: `about.html`, `css/site.css`, `img/from-about.png`, `img/from-css.png`.

---

### bundle/secret-in-js

**Tests:** the secret check covers every bundle file. It finds a secret in a linked `.js` file, and in a `.js` file that a linked page loads. It does not scan a `.js` file that nobody links. The token is never in a committed file (push protection). **Run-time token:** `ghp_` and 36 times `a`, as in the test `a_secret_stops_the_upload_unless_allowed`.

**Tree:**

```text
secret-in-js/
  page.html
  deep.html
  app.js
  other.js
  js/
    deep.js
```

**`page.html`**

```html
<!doctype html>
<script src="app.js"></script>
<a href="deep.html">Deep</a>
```

**`deep.html`**

```html
<script src="js/deep.js"></script>
```

**`app.js`**

```js
// The test writes a token here at run time.
```

**`other.js`**

```js
// The test writes a token here at run time. Nobody links this file.
```

**`js/deep.js`**

```js
// The test writes a token here at run time.
```

**Built at run time** (in a temp copy of the case):

| file | new content |
|---|---|
| `app.js` | two empty lines, then `let t = "<token>";` (the secret is on line 3) |
| `other.js` | the same as `app.js` |
| `js/deep.js` | `let t = "<token>";` (the secret is on line 1) |

**Run 1: `shelf check page.html`**

```text
start:  page.html
kind:   folder
files:  app.js, deep.html, index.html, js/deep.js
warn:   none
error:  app.js:3 | a GitHub token
error:  js/deep.js:1 | a GitHub token
```

Exactly two errors. No error for `other.js`. No message holds the token. Each message ends with the hint `add --allow-secrets`.

**Run 2: `shelf check page.html --allow-secrets`**

```text
start:  page.html
kind:   folder
files:  app.js, deep.html, index.html, js/deep.js
warn:   app.js:3 | a GitHub token | secret
warn:   js/deep.js:1 | a GitHub token | secret
error:  none
```

---

### bundle/limits

**Tests:** the size limit and the file limit count the bundle only. The folder holds more files and bytes than the bundle. The test uses small limits through a test-only function, as `limits_count_files_and_folders` does in `checks.rs`.

**Tree:**

```text
limits/
  page.html
  unlinked.bin
  css/
    a.css
  img/
    p.png
  junk/
    1.txt
    2.txt
    3.txt
    4.txt
    5.txt
    6.txt
```

**`page.html`**

```html
<!doctype html>
<link rel="stylesheet" href="css/a.css">
<img src="img/p.png">
```

**`css/a.css`**

```css
p { color: red; }
```

**Placeholders:** `img/p.png`, `junk/1.txt`, `junk/2.txt`, `junk/3.txt`, `junk/4.txt`, `junk/5.txt`, `junk/6.txt`

**`unlinked.bin`:** exactly 1000 characters `x`, with no line feed. Nobody links it.

**The bundle:** `css/a.css`, `img/p.png`, `index.html`. That is 3 files and 2 folders (`css`, `img`), so 5 entries. The test reads the sizes from the disk: S = size of `page.html` + size of `css/a.css` + size of `img/p.png`. The whole folder holds 10 files, 3 folders (13 entries), and more than S + 1000 bytes.

**Runs** (`start: page.html`, `files: css/a.css, img/p.png, index.html`):

```text
limits: bytes = S, entries = 5      ->  error: none; Upload.bytes = S
limits: bytes = S, entries = 4      ->  exactly 1 error (files and folders)
limits: bytes = S - 1, entries = 5  ->  exactly 1 error (size)
```

---

## 5. Warning cases (feature 2)

All cases here are folders. The command is `shelf check <case-folder>`, unless the case says otherwise. Each run is also run with `--verbose`. The CLI counts the warnings in the same way for both. The `group:` lines say what the default output shows. The test checks counts and which warnings show. It does not check exact words. The layout below is only an example. The implementer chooses the words:

```text
! index.html: 32 warnings
  index.html:2: missing/m01.png is not in the upload.
  ... (5 lines)
  and 27 more
```

### warnings/many-in-one-file

**Tests:** one file with 32 warnings (30 files, and two of them again). Good links in the same file do not count. A link that repeats counts each time (the CLI does not remove repeats). Default: 5 shown, `and 27 more`. `--verbose`: all 32.

**Tree:**

```text
many-in-one-file/
  index.html
```

**`index.html`**

```html
<!doctype html>
<img src="missing/m01.png">
<img src="missing/m02.png">
<img src="missing/m03.png">
<img src="missing/m04.png">
<img src="missing/m05.png">
<img src="missing/m06.png">
<img src="missing/m07.png">
<img src="missing/m08.png">
<img src="missing/m09.png">
<img src="missing/m10.png">
<img src="missing/m11.png">
<img src="missing/m12.png">
<img src="missing/m13.png">
<img src="missing/m14.png">
<img src="missing/m15.png">
<img src="missing/m16.png">
<img src="missing/m17.png">
<img src="missing/m18.png">
<img src="missing/m19.png">
<img src="missing/m20.png">
<img src="missing/m21.png">
<img src="missing/m22.png">
<img src="missing/m23.png">
<img src="missing/m24.png">
<img src="missing/m25.png">
<img src="missing/m26.png">
<img src="missing/m27.png">
<img src="missing/m28.png">
<img src="missing/m29.png">
<img src="missing/m30.png">
<a href="https://example.com/">External</a>
<a href="#top">Top</a>
<img src="missing/m01.png">
<img src="missing/m02.png">
```

**Run: `shelf check many-in-one-file`**

```text
start:  many-in-one-file
kind:   folder
files:  index.html
warn*:  index.html:2-31 | missing/m{01..30}.png | missing
warn:   index.html:34 | missing/m01.png | missing
warn:   index.html:35 | missing/m02.png | missing
error:  none
group:  index.html | total 32 | shows lines 2,3,4,5,6 | and 27 more
verbose: index.html | total 32 | shows all 32 | no "and more" line
```

---

### warnings/several-files

**Tests:** four files, each with 2 to 4 warnings. No file passes 5, so there is no `and more` line. Groups are in bytewise order of the label: `a.html`, `css/site.css`, `index.html`, `sub/b.html`. `about/index.html` has no warning, so it has no header. Warnings in a `.css` file are grouped under the CSS file.

**Tree:**

```text
several-files/
  index.html
  a.html
  about/
    index.html
  css/
    site.css
  sub/
    b.html
```

**`index.html`**

```html
<!doctype html>
<link rel="stylesheet" href="css/site.css">
<a href="a.html">A</a>
<a href="sub/b.html">B</a>
<img src="/logo.png">
<img src="gone.png">
<a href="../up.html">Up</a>
```

**`a.html`**

```html
<a href="index.html">Home</a>
<img src="a-gone.png">
<img src="a-gone-too.png">
```

**`sub/b.html`**

```html
<a href="../index.html">Home</a>
<img src="b1.png">
<img src="b2.png">
<img src="/b3.png">
<a href="../about">About</a>
```

**`css/site.css`**

```css
body { background: url(bg1.png); }
.a { background: url("bg2.png"); }
.b { background: url('/bg3.png'); }
```

**`about/index.html`**

```html
<p>About</p>
```

**Run: `shelf check several-files`**

```text
start:  several-files
kind:   folder
files:  a.html, about/index.html, css/site.css, index.html, sub/b.html
warn:   a.html:2 | a-gone.png | missing
warn:   a.html:3 | a-gone-too.png | missing
warn:   css/site.css:1 | bg1.png | missing
warn:   css/site.css:2 | bg2.png | missing
warn:   css/site.css:3 | /bg3.png | root
warn:   index.html:5 | /logo.png | root
warn:   index.html:6 | gone.png | missing
warn:   index.html:7 | ../up.html | above
warn:   sub/b.html:2 | b1.png | missing
warn:   sub/b.html:3 | b2.png | missing
warn:   sub/b.html:4 | /b3.png | root
warn:   sub/b.html:5 | ../about | folder
error:  none
group:  a.html | total 2 | shows lines 2,3 | no "and more" line
group:  css/site.css | total 3 | shows lines 1,2,3 | no "and more" line
group:  index.html | total 3 | shows lines 5,6,7 | no "and more" line
group:  sub/b.html | total 4 | shows lines 2,3,4,5 | no "and more" line
```

---

### warnings/boundary

**Tests:** the edge of the limit. `five.html` has exactly 5 warnings: all 5 show, no `and more`. `six.html` has exactly 6: 5 show, then `and 1 more`. `index.html` has no warning: no header. With `--verbose`, `six.html` shows all 6.

**Tree:**

```text
boundary/
  index.html
  five.html
  six.html
```

**`index.html`**

```html
<!doctype html>
<a href="five.html">Five</a>
<a href="six.html">Six</a>
<a href="https://example.com/">External</a>
```

**`five.html`**

```html
<!doctype html>
<img src="f1.png">
<img src="f2.png">
<img src="f3.png">
<img src="f4.png">
<img src="f5.png">
```

**`six.html`**

```html
<!doctype html>
<img src="s1.png">
<img src="s2.png">
<img src="s3.png">
<img src="s4.png">
<img src="s5.png">
<img src="s6.png">
```

**Run: `shelf check boundary`**

```text
start:  boundary
kind:   folder
files:  five.html, index.html, six.html
warn*:  five.html:2-6 | f{1..5}.png | missing
warn*:  six.html:2-7 | s{1..6}.png | missing
error:  none
group:  five.html | total 5 | shows lines 2,3,4,5,6 | no "and more" line
group:  six.html | total 6 | shows lines 2,3,4,5,6 | and 1 more
verbose: six.html | total 6 | shows all 6 | no "and more" line
```

`index.html` has no group.

---

### warnings/mixed-kinds

**Tests:** five kinds of warning in one file, with the kinds in a set order. The first five (all different kinds) show. The hidden three include repeats of two kinds. One warning comes from a `<style>` block. Good links (`https:` and `#top`) do not count.

**Tree:**

```text
mixed-kinds/
  index.html
  about/
    index.html
  img/
    photo.png
```

**`index.html`**

```html
<!doctype html>
<img src="/logo.png">
<img src="gone.png">
<img src="img/Photo.png">
<a href="about">About</a>
<a href="../up.html">Up</a>
<style>
body { background: url(gone-bg.png); }
</style>
<img src="/second-root.png">
<img src="img/PHOTO.png">
<a href="https://example.com/">External</a>
<a href="#top">Top</a>
```

**`about/index.html`**

```html
<p>About</p>
```

**Placeholders:** `img/photo.png`

**Run: `shelf check mixed-kinds`**

```text
start:  mixed-kinds
kind:   folder
files:  about/index.html, img/photo.png, index.html
warn:   index.html:2 | /logo.png | root
warn:   index.html:3 | gone.png | missing
warn:   index.html:4 | img/Photo.png | case
warn:   index.html:5 | about | folder
warn:   index.html:6 | ../up.html | above
warn:   index.html:8 | gone-bg.png | missing
warn:   index.html:10 | /second-root.png | root
warn:   index.html:11 | img/PHOTO.png | case
error:  none
group:  index.html | total 8 | shows lines 2,3,4,5,6 | and 3 more
verbose: index.html | total 8 | shows all 8 | no "and more" line
```

---

### warnings/per-file-limit

**Tests:** each file has its own limit. A CSS file with 7 warnings shows 5 and `and 2 more`. `index.html` with 6 shows 5 and `and 1 more`. `other.html` with exactly 5 shows all. The cut in one file does not change another file. Groups are in the order `css/site.css`, `index.html`, `other.html`.

**Tree:**

```text
per-file-limit/
  index.html
  other.html
  css/
    site.css
```

**`index.html`**

```html
<!doctype html>
<link rel="stylesheet" href="css/site.css">
<a href="other.html">Other</a>
<img src="i1.png">
<img src="i2.png">
<img src="i3.png">
<img src="i4.png">
<img src="i5.png">
<img src="i6.png">
```

**`css/site.css`**

```css
.c1 { background: url(c1.png); }
.c2 { background: url(c2.png); }
.c3 { background: url(c3.png); }
.c4 { background: url(c4.png); }
.c5 { background: url(c5.png); }
.c6 { background: url(c6.png); }
.c7 { background: url(c7.png); }
```

**`other.html`**

```html
<!doctype html>
<img src="o1.png">
<img src="o2.png">
<img src="o3.png">
<img src="o4.png">
<img src="o5.png">
```

**Run: `shelf check per-file-limit`**

```text
start:  per-file-limit
kind:   folder
files:  css/site.css, index.html, other.html
warn*:  css/site.css:1-7 | c{1..7}.png | missing
warn*:  index.html:4-9 | i{1..6}.png | missing
warn*:  other.html:2-6 | o{1..5}.png | missing
error:  none
group:  css/site.css | total 7 | shows lines 1,2,3,4,5 | and 2 more
group:  index.html | total 6 | shows lines 4,5,6,7,8 | and 1 more
group:  other.html | total 5 | shows lines 2,3,4,5,6 | no "and more" line
```

---

### warnings/one-file-many

**Tests:** the one-file path. The start file is `page.html`, and nothing it links exists, so the upload is one file and every link gives `outside`. 8 warnings: 5 show, `and 3 more`.

**Tree:**

```text
one-file-many/
  page.html
```

**`page.html`**

```html
<!doctype html>
<img src="p1.png">
<img src="p2.png">
<img src="p3.png">
<img src="p4.png">
<img src="p5.png">
<img src="p6.png">
<img src="p7.png">
<img src="p8.png">
```

**Run: `shelf check page.html`** (the start is the file, not the folder)

```text
start:  page.html
kind:   file
files:  page.html
warn*:  page.html:2-9 | p{1..8}.png | outside
error:  none
group:  page.html | total 8 | shows lines 2,3,4,5,6 | and 3 more
verbose: page.html | total 8 | shows all 8 | no "and more" line
```

---

### warnings/bundle-grouping

**Tests:** features 1 and 2 together. The start page is `page.html`. Warnings in a bundle are grouped by the real label: `page.html` (not `index.html`), `css/site.css`, and `pages/long.html`. Groups are in the order `css/site.css`, `page.html`, `pages/long.html`. The linked page has 7 warnings: 5 show, then `and 2 more`.

**Tree:**

```text
bundle-grouping/
  page.html
  css/
    site.css
  img/
    bg.png
  pages/
    long.html
```

**`page.html`**

```html
<!doctype html>
<link rel="stylesheet" href="css/site.css">
<a href="pages/long.html">Long</a>
<img src="gone-a.png">
<img src="/root.png">
```

**`css/site.css`**

```css
body { background: url(../img/bg.png); }
.x { background: url(missing-bg.png); }
```

**`pages/long.html`**

```html
<!doctype html>
<img src="m1.png">
<img src="m2.png">
<img src="m3.png">
<img src="m4.png">
<img src="m5.png">
<img src="m6.png">
<img src="m7.png">
```

**Placeholders:** `img/bg.png`

**Run: `shelf check page.html`**

```text
start:  page.html
kind:   folder
files:  css/site.css, img/bg.png, index.html, pages/long.html
warn:   css/site.css:2 | missing-bg.png | missing
warn:   page.html:4 | gone-a.png | missing
warn:   page.html:5 | /root.png | root
warn*:  pages/long.html:2-8 | m{1..7}.png | missing
error:  none
group:  css/site.css | total 1 | shows line 2 | no "and more" line
group:  page.html | total 2 | shows lines 4,5 | no "and more" line
group:  pages/long.html | total 7 | shows lines 2,3,4,5,6 | and 2 more
verbose: pages/long.html | total 7 | shows all 7 | no "and more" line
```

---

## 6. Notes for the test author

- **Where the tests go.** The CLI is one binary crate. `checks`, `links`, and `upload` are modules, not a library. Module tests (`#[cfg(test)]` in `checks.rs`) can call the check function with the path `concat!(env!("CARGO_MANIFEST_DIR"), "/tests/fixtures/bundle/<id>")`. Output tests use `Command::new(env!("CARGO_BIN_EXE_shelf"))` with `NO_COLOR=1`, as `upload_tests.rs` does. `check` needs no server and no key.
- **trycmd.** `tests/cmd/**/*.trycmd` copies its `.in` folder to a temp folder. A relative path to `tests/fixtures` does not work there. Use the integration test for the `warnings/` output.
- **Old tests stay.** The cases in `tests/cmd/check/*.trycmd` must pass without a change in the files that they check. Only the output text changes, because of the grouping: `links.trycmd` (5 warnings in `index.html` become one group of 5, the edge case) and `one-file.trycmd` (1 warning in `page.html` becomes one group of 1). Update them with `TRYCMD=overwrite`, and read the diff.
- **Run-time cases.** `symlinks` and `secret-in-js` copy their folder first. Add a small helper `copy_dir(src, dst)` in the test. Do not change the fixture folder.
- **Time limit.** Run the `cycles` case in a thread with a 10-second limit, or run the binary with a timeout.
- **Sizes.** Tests that need a byte count read it from the disk (the `limits` case). The plan has no fixed byte counts.

## 7. Decisions to confirm (the plan chose a default for each)

1. **Label of the start page.** Warnings name the start page by its real name (`page.html`), not by `index.html`. This matches today's one-file output. The Owner edits `page.html`.
2. **One file or folder (K2).** A result with nothing added stays one file, and then all relative links give `outside`, even a missing or wrong-case link. Cases: `one-file` run 2, `link-back-to-start` run 5.
3. **Link to `index.html` or `./` with no real `index.html` (L11).** It goes to the start page as packed: no warning. The error is only for a **real** `index.html` in the root. Cases: `link-back-to-start` runs 4 and 5, `index-rules`.
4. **Folder link without `/` (L7).** Warning `folder`, not followed. The simplest rule.
5. **Symlinks (L6).** A link to a symlink, or through a symlinked folder, is a warning and is not followed. This also keeps the Owner from sending private files by mistake.
6. **Repeated bad links.** Each one gives a warning (`many-in-one-file` has 32). If the implementer removes repeats, change that case.
7. **Order (O1).** Groups are in bytewise order of the label, not in the order of discovery. This gives a stable output. It is also what `check()` gives today for folders.
8. **`@import "x.css"` (L1).** It stays unseen, as today. The case `css-import` pins that.
9. **Other warnings (G5).** The `#` name warning and the secret warnings (with `--allow-secrets`) are not part of the grouping unless the implementer decides so. The cases do not group them.
10. **Flags.** `--verbose` is on `check` and on `upload`. N = 5 is a constant. If the implementer adds a flag for N, add boundary runs with the new value.

## 8. Ideas out of scope (for `docs/suggestions.md`)

- Read `srcset`, `<source srcset>`, `poster`, `<object data>`, and `<meta content>` links.
- Read `@import "x.css"` (a bare string) and `image-set()`.
- Read `style="..."` attributes.
- Handle `<base href>`. Today a `<base href="sub/">` changes how the browser reads all links, and the CLI does not see it.
- Make `shelf check` list the bundle files. A page can pull in files the Owner forgot (for example a linked private PDF), and they become part of the Site.
- Move the `warnings/` cases to trycmd tests with a `cwd` setting, to check the exact output text.
