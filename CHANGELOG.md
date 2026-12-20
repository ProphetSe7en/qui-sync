# Changelog

## v0.6.20-dev

### Changed

- **A subscription with only Global rules no longer asks for an instance.** When a subscription follows the `global` folder, the Subscribe tab shows **Sync to: Global rules**, and Plan and Apply work without picking an instance. Auto-sync works the same way. Before, you had to pick an instance even though nothing was written to it.
- **Subscriptions with both kinds of rules explain where the Global rules go:** to your Global rules, whatever instance you pick.
- golang.org/x/crypto 0.61.0.

## v0.6.19-dev

### Changed

- **Settings says which rights the Qui API key needs.** In Qui 1.38 and newer you choose what a key may do; qui-sync needs at least Instances: Read and Automations: Write. The README and the how-to say the same.
- **The README explains login and configuration:** the environment variables, the volumes, and what to set before you put qui-sync behind a reverse proxy.
- **Bug reports and feature requests on GitHub now use a form.**
- The image is built on Alpine 3.25, with golang.org/x/crypto 0.60.0.

## v0.6.18-dev

### Changed

- **Global rules are now first under Published instances,** the same place as in Qui and on the Backup tab.

## v0.6.17-dev

### Changed

- **The Publish tab tells you when your Qui is too old for Global rules.** Before, the Global rules row was just missing. The note says which version you need.

### Fixed

- **Refresh under Published instances now updates the Global rules too.** After updating Qui, you had to reload the page before they showed up.

## v0.6.16-dev

### Added

- **Share Global rules.** Click **Share Global rules** under Published instances to publish the rules you keep under Global in Qui. They get a folder of their own, `global`, and you choose which ones to include, as for an instance. It is off until you turn it on.
- **Subscribe to Global rules.** Rules shared as Global are added to your own Global rules, switched off, and the plan shows which ones they are. If your Qui is older than 1.38, or your API key is limited to certain instances, you can add them to one instance instead.
- **Rules that move to or from Global.** When someone you subscribe to makes a rule Global, yours stays on your instance until you choose **Move to Global** or **Keep on my instance**. Your trackers and intervals come along when it moves. If you already have the Global rule, from another subscription for example, **Use my Global rule** avoids a second copy. Newer versions of Qui let a moved rule run only on the instance it came from, so check which instances it runs on before you turn it on. When several rules move at once, you can answer for all of them with **Move all to Global** or **Keep all where they are**.
- **Import file for Qui.** qui-sync can put all your shared rules in one file, `qui-workflows.json`, that people without qui-sync import straight into Qui 1.38 or newer. Rules that are the same in all your folders go in once, as Global rules. Download it from the Publish tab, or add it to your repository and let exports update it. The list of how the rules are divided also helps you find rules of your own that could be Global. Compare their trackers and paths in Qui first, since those are not in the shared files.
- **A heads-up in the preview** when a Global rule runs on only some of your instances, since that choice is not shared. A rule with a condition on one of your own instances is not published.

### Changed

- **A shared rule you make Global in Qui keeps being shared** when you share your Global rules. Its file moves to the `global` folder instead of being left behind or archived.
- **Each version has its own image tag**, such as `0.6.16-dev`, next to `dev`. You can stay on a version or go back to it.
- **The folder name `global` is kept for Global rules.** An instance can no longer be given that name.

**Before you share Global rules:** ask your subscribers to update qui-sync first. An older version adds them to a single instance, and sees a rule that moved as one removed and one new.

**Going back to an older version:** v0.6.15 and earlier cannot read the data this version saves. Your data from before the update is kept automatically, and qui-sync tells you where the first time you open it. The [how-to guide](docs/how-to.md#i-want-to-go-back-to-the-previous-version) has the steps.

## v0.6.15-dev

### Added

- **Backup and restore for Global rules.** Qui 1.38 added rules that run on every instance, and backups did not include them. They now have their own row on the Backup tab, and every schedule backs them up too. If your Qui API key is limited to certain instances, Qui does not give it Global rules, and the row says so.

### Changed

- **Rules you move to Global in Qui are no longer treated as deleted.** Publish lists them on their own and leaves the shared version in the repository unless you choose to archive it. Restoring an older backup leaves them out, so the rule does not end up on the instance as well.

### Fixed

- **Two schedules set to the same time** no longer report a failed backup for an instance they both cover.
- **"Delete after 0 days" now means never, as the form says.** Backups beyond the "keep at least" number were still deleted. If another schedule covers the same instance and deletes after a number of days, the backups are kept too.

## v0.6.14-dev

### Changed

- **Clearer wording.** On-screen text, messages and log lines are easier to read. Nothing works differently.

## v0.6.13-dev

### Security

- **Limited password guessing.** Login, the setup wizard and password change accept 5 attempts per minute from one address, then ask you to wait, saying how long. With HTTP Basic authentication the same limit applies to wrong passwords on any page, while a browser sending the right password is never held back. Each failed attempt is logged on one line with the address, username and browser, which fail2ban or CrowdSec can match.
- **Passphrases are accepted.** A password of 16 or more characters no longer needs a mix of character types. Passwords longer than 72 bytes are refused, because only the first 72 would count.
- **The login form is only used in Forms mode.** With Basic authentication, the browser's own login box is the way in.

## v0.6.12-dev

### Changed

- **Auto-sync leaves rules you changed in Qui alone.** Every subscribed rule now has a status: up to date, update available, changed in Qui, update plus your change, missing in Qui, or needs review. Auto-sync writes a rule only when the repo or your saved changes have something new and the rule is untouched in Qui, instead of rewriting every rule on every run. A rule you edited in Qui shows on the Subscribe tab with **Keep my version** and **Use the repo's version**.
- **Publishing no longer overwrites changes made on GitHub.** A rule file that was changed, renamed or deleted in the repository without going through Qui, for example by a merged pull request, used to be replaced with your Qui version on the next publish. It is now listed on the Publish tab under **Changes on GitHub not in your Qui**. **Take into my Qui** brings the change in (your trackers, on/off, dry run and notify settings stay as they are), **Stop sharing it** handles a rule deleted on GitHub, and ticking **Publish mine** puts your version back on purpose. Rule files with no rule in your Qui are offered as new rules, created switched off. This replaces the old Apply to Qui button.
- **Qui is backed up before every write.** Apply, auto-sync, Take into my Qui and restore save a backup of the Qui instance first, and write nothing if the backup fails. These show in the Backups list as "before sync" or "before restore", and the newest 10 of each are kept per instance.
- **A restore tells you what it did.** Rules that could not be restored are listed with the reason. Subscribed rules follow a rule restored from backup under a new id when its name and content match. Two rules with the same name are each put back in their own place, and when a name cannot tell them apart, the restore says so instead of guessing.
- **Version and a Support project link under the logo.** The link opens a new **Support qui-sync** section at the bottom of Settings.

### Fixed

- **Updates keep fields the repo rule does not have.** A setting that only exists in your Qui, for example from a newer Qui version, is no longer reset on every update.
- **A repository that stops answering no longer holds up auto-sync** for every other subscription. Downloads, push, pull and reset give up after a few minutes, and no stray processes are left behind.
- **A push that runs into a conflicting change on GitHub** no longer leaves the working copy half-merged.
- **Skipping a rule and including it again** keeps it linked to the same Qui rule, and turning Auto off or skipping a rule while auto-sync is running takes effect for that run too.
- **Create new for all** saves the choice for each rule, so Apply creates them as asked.
- **Saves no longer collide.** Two saves at once, such as auto-sync and a click in the UI, could leave a broken state file. Each rule Apply creates is also remembered straight away, so a run that stops partway does not create it again later.
- **Priority, exclude and category changes made while publishing are kept,** and renaming a category moves its rule files with it.
- **Descriptions in rule files are kept** when the rule is published again.
- **Restore no longer risks removing the backup it is restoring** when the backup list is full.

### Upgrading

- State files now record the version that wrote them, and a later qui-sync that changes the format keeps the old file next to the new one. Going back from this version to v0.6.11 or older loses the new per-rule records (what was applied and published), so the first runs after a downgrade treat rules as new. From this version on, an older qui-sync refuses to start on newer state files instead.

## v0.6.11-dev

### Fixed

- **A customization qui-sync can't read no longer gets overwritten.** If a rule has a customization saved by an older build, or by a newer one after you went back a version, Apply and auto-sync used to treat the rule as not customized and put the repo version into Qui. The rule is now left unchanged in Qui and listed under Needs review, where you can capture it again or drop it. Auto-sync names these rules in the log.

### Security

- **Your saved Qui API key and tokens stay with the address they were saved for.** When you change the Qui URL, a subscription's repo URL, or your Publish repository, the saved key or token is no longer reused for the new address. Type it again when you change the address. Testing a connection with the key field left blank works as before for the saved address.
- **The API key is not sent to another server.** If your Qui address redirects to a different host, or from https to http, qui-sync now stops with a message telling you which address to use instead of following it.
- **Subscribed repos can only supply rule files.** Files in a repo that are links to somewhere else are ignored, so a repo can't make qui-sync read other files in the container.
- **Restore only reads the backup you picked.**
- **Built with current Alpine security fixes.** The image now picks up Alpine's package updates at build time, which brings openssl 3.5.10 in place of 3.5.9.

## v0.6.10-dev

### Fixed

- **The changelog no longer drops a folder's rules.** When one export changed the same rule in two folders, say `movies/Delete: noHL Tier 1` and `series/Delete: noHL Tier 1`, a second export on the same day kept only one of them in that day's section. Entries were matched on the rule name alone, and a name is only unique inside its folder, so one folder's line replaced the other's. Both are kept now. Previous days were never affected, and the rule files themselves were always correct.

### Changed

- **Your note becomes the commit message.** When you write a note for an export, it is now the commit's first line, so your repository history reads in your words instead of "updated 6 rules". The generated summary and the list of rules move into the commit body, and a long note is shortened on the first line with the full text kept underneath. Exports without a note are unchanged.

## v0.6.9-dev

### Changed

- **Two rules on the same priority are flagged instead of quietly resolved.** When a number is shared, the list has to fall back to ordering by name, so a number you typed to move a rule up could land it below the rule already sitting there. Shared numbers now show in amber and say which other rules are on that number. Rules you exclude from export are left out of this, since a number they share changes nothing about what reaches your repository. The reliable way round it stays the same: order your rules in Qui and use "Use Qui's order" here.

## v0.6.8-dev

### Added

- **See what changed inside a rule's conditions.** A changed rule used to list conditions as a field name with nothing behind it. The preview now expands: click the field list on a row and you get a line per difference, written the way the rule reads, such as "conditions added: TAGS EQUAL Tier2", "conditions removed: RATIO GREATER_THAN 2" or "delete.mode: deleteWithFiles → delete". A condition that moved position is not reported, only one whose meaning changed, and a rule rewritten from top to bottom shows the first changes and a count of the rest.

## v0.6.7-dev

### Added

- **Put an instance back on Qui's order.** Setting a rule's priority by hand pins it, so moving that rule around in Qui no longer changes where it lands in your repository. The per-rule reset button undoes one at a time; a new "Use Qui's order" button on the rules toolbar clears them all for an instance. It only appears when something is pinned, and it lists what will change before anything happens.

## v0.6.6-dev

### Added

- **The Publish preview says what a value was and what it became.** A row that changed used to name the fields, such as "(sortOrder)". It now shows the values too, "(sortOrder 3 → 5)", with the full list on hover when a rule changed in several places. Nested blocks like conditions are still named without values, because a condition tree does not fit on one line.

## v0.6.5-dev

### Changed

- **Commit messages say what the export did.** An export that mixes kinds used to be summarised as "44 changes", which is all GitHub shows in a file list. It now reads "41 updated, 2 added, 1 archived". Exports of a single kind, and single-rule exports that name the rule, are unchanged.

### Fixed

- **A rule you delete and create again in Qui keeps its place.** Qui gives a recreated rule a new internal id, and Publish used to read that as two separate things: one rule added under a "-2" name, and the original rule removed. Because a rule's file is named after the rule, the archive step then moved the file out of the repository and the rule was left with no file at all. Publish now recognises the rule by its name and folder, so it keeps its original name, stays in place, and shows up as a normal update. If you already committed an export where this happened, the next one puts the file back and removes the leftover copy from `archive/`.

## v0.6.4-dev

### Security

- **Built on current, supported versions.** qui-sync now builds with Go 1.27 instead of Go 1.24, which no longer receives security fixes, and runs on Alpine 3.24 instead of Alpine 3.21, which reached end of life on 2026-11-01. This picks up fixes for known issues in Go's HTML templates, TLS and HTTP handling. The `golang.org/x/crypto` library is updated to v0.58.0.
- **Verified download.** The bundled cronstrue library is checked against a fixed checksum during the build.

## v0.6.3-dev

### Changed

- **Tooltips, help text, and descriptions reworked for clarity.** Many of the in-app hints, the Subscribe and Publish how-it-works panels, and the README and how-to docs read more cleanly now. Repeated label-and-dash patterns were varied with periods, colons, and shorter sentences. A few doc strings that quoted UI text now match what the UI actually shows (the token-validation status was the most visible drift).

## v0.6.2-dev

### Added

- **A tip on the Detect changes screen.** When you capture a customization, a short note now reminds you that it saves everything currently different from the repo. If something should stay in sync with the repo instead, sync first, change only what you want to keep, then detect again.

## v0.6.1-dev

### Fixed: customize now handles grouped conditions

Rules that wrap their conditions in groups (an OR with several AND
branches, the usual shape for delete rules) are now customised
correctly. Adding, editing, or removing a single condition inside a
group is captured as just that one change. Maintainer updates to the
other conditions in the same group, such as a changed torrent-age
threshold, now come through on sync instead of being held back by your
saved copy.

If you customised a grouped rule on the previous build, open it, run
Detect changes once, and Save to re-capture it in the new form.

## v0.6.0-dev

Customize now survives upstream reorganisations cleanly.

### Changed — Customize subscribed rules

Previously, adding a condition near the top of a rule's conditions list
could revert maintainer changes elsewhere in the same list on the next
sync. That happened because each captured edit was tied to its index
position, so anything that shifted indices read as "user changed all of
this." Inserting at the end was the workaround.

The new engine matches edits by the content of each condition, not by
its position. You can add, modify, or remove conditions anywhere — at
the top, in the middle, at the end — and only your specific change is
captured. Maintainer updates to unrelated conditions still apply on
every sync.

A few other improvements that fall out of the rewrite:

- **Smaller customize files.** A single inserted condition is now one
  entry, not a dozen position-replacements.
- **Cleaner Detect-changes view.** The change-list shows the actual
  things you changed (added condition, modified value, removed
  condition) instead of raw position-by-position diffs. The visual
  presentation is intentionally minimal in this release — a richer
  human-readable summary lands in the next update.
- **Better conflict messages.** If you and the maintainer both edited
  the same field between syncs, you get a "both sides changed this"
  notice with the two values shown — instead of your edit silently
  winning.
- **Stricter same-field detection.** A change to (for example) a
  `GREATER_THAN` condition no longer accidentally matches a sibling
  `LESS_THAN` condition on the same field.

### Migration — re-create existing customizations

Customizations saved before this release are in the previous format,
which the new engine cannot read. They stay on disk untouched, but they
will not be applied during sync until you re-create them in the new
format.

**To migrate:** open each customized rule, click **Detect changes** on
the Customize toggle, review the change list, and click Save. The new
format takes over from there.

A one-click migration with a startup banner is planned for the next
release; for now the manual click-through is the safe path.

## v0.5.0-dev

### New — Customize subscribed rules

You can now keep your personal edits to subscribed rules across upstream
updates.

On the Subscribe tab, every linked rule has a new **Customize** toggle.
Turn it on, edit the rule directly in Qui, then click **Detect changes**
to save your edits as a personal customization. qui-sync re-applies them
on every sync — so when the maintainer updates the rule, you get their
changes alongside your personal touches.

Two safety nets:

- **Setup-time check.** When you Plan a fresh subscription against a Qui
  rule that already differs from upstream, qui-sync flags it before the
  first sync overwrites anything.
- **Conflict resolution.** If upstream restructures a rule in a way that
  breaks your customization, you get a clear notice with three choices —
  Re-capture (edit again to match the new shape), Drop (revert to
  upstream), or Close (leave it for later).

Tracker patterns, enabled state, intervals, and other user-owned fields
are still preserved automatically — Customize is only needed for
structural edits like adding/modifying conditions or changing an
action's mode.

### New — Browser URL setting for "Open in Qui"

Settings → Qui connection has a new optional **Browser URL** field. Set
it when the URL qui-sync uses to talk to Qui (often a Docker container
name like `http://qui:7476`) differs from what your browser reaches
Qui at (e.g. `http://192.168.0.10:7476`). Leave it blank if your URL is
already browser-reachable. Used by the "Open in Qui ↗" deep-link in
the Customize flow.

## v0.4.4-dev

### Fixed — Hide backups from GitHub

The "Hide backups from GitHub" toggle now covers per-rule export
backups in addition to full-instance snapshots. Before, only
snapshots from the Backup tab were ignored — the smaller
`<rule>-<date>.json` files Publish creates when a rule is modified
or replaced still ended up pushed on the next Commit. One check now
stops both kinds.

Files already on GitHub stay there until you remove them manually —
the toggle only stops future Commits from including them.

### Changed — Trusted proxies accepts CIDR ranges

`TRUSTED_PROXIES` now accepts CIDR ranges (e.g. `172.19.0.0/24`)
alongside literal IPs. Useful for reverse-proxy deployments where
the proxy runs on a Docker bridge with dynamic container IPs — one
CIDR covers every container instead of listing each one.

## v0.4.3-dev

Newest entries land at the top of each section. v0.4.2 merged
same-day Commits but appended new bullets to the bottom; reading the
file you couldn't tell what you just did versus what you did this
morning. Same-day activity now reads chronologically reverse — the
most recent change is the first line.

### Fixed — Publish

- **Newest at top inside each group.** A later same-day Commit
  touching a different rule now prepends that bullet to the top of
  its group instead of appending after the morning's entries.
- **Same-rule upsert moves to top.** Re-touching a rule later in the
  day (e.g. to add a comment) replaces the old bullet AND moves it
  to the top of the group — so the most recent change to a rule is
  always at the top.
- **New group lands on top.** If your afternoon Commit introduces a
  group that wasn't in the morning section (e.g. you renamed
  something for the first time today), the new `### Renamed` block
  appears above the existing `### Updated` block.

## v0.4.2-dev

Same-day Commits now stack in `CHANGELOG.md` instead of overwriting
each other. This pairs with v0.4.1's per-rule include filter: an
afternoon Commit that publishes a single rule no longer wipes the
morning's entries from the file.

### Fixed — Publish

- **CHANGELOG.md preserves earlier-today entries on a same-day Commit.**
  Before: the second Commit of the day rewrote today's section with
  only its own changes, dropping the morning's bullets. After: bullets
  from earlier commits stay; new entries are merged in (same rule
  appearing twice = later wins, comment updates).
- The global "Edit note" still wins when you type a new one. A blank
  note on a follow-up Commit leaves the existing note alone instead of
  blanking it out.
- Hand-edited heading suffixes (e.g. `## 2026-05-17 (release)`) and
  manual bullets you added by hand survive the merge.

### Notes

Git history of `CHANGELOG.md` was always intact (every export creates
its own commit and the file's prior state is in `git log`). The fix is
in the working-copy file you actually look at on GitHub — now reads
"everything I pushed today" instead of "only the last batch".

## v0.4.1-dev

Publish-side ergonomics: pick which changes go up this round, optionally
attach a per-change reason, and get a real commit message on GitHub.

### New — Publish

- **Uncheck rows to leave them for next time.** Every line in the
  Preview list (Added / Updated / Renamed / Archived / Moved) now has
  a checkbox. Uncheck a row and Commit will skip it — the file on disk
  stays as-is, your state stays as-is, and the change comes back into
  the next Preview so you can revisit it. Handy when a rule is still
  WIP or you want to push one rename in its own commit. Each section
  also has an **Include all / Exclude all** toggle.

- **Add an optional reason per change.** Click the 💬 button on a row
  to open an inline reason field. What you type lands two places:
  - The CHANGELOG.md bullet as an italic suffix
    (`"Foo" → "Foo (HD)" — *added HD suffix for Sonarr 4K profile*`).
  - The git commit message body, indented under the rule's bullet —
    so anyone reading the GitHub commit gets the *why*, not just the *what*.
  Empty reasons render nothing — they're entirely optional. The global
  "Edit note" field is unchanged: that's still for *why this batch as
  a whole*; the per-rule reasons are for *why this specific change*.

- **Real git commit messages.** Was: every export produced a commit
  with subject `qui-sync export`. Now: the subject describes what
  actually changed. A single rename becomes
  `qui-sync: rename movies/Foo → Foo (HD)`. A batch of renames becomes
  `qui-sync export — renamed 5 rules`. A mixed batch becomes
  `qui-sync export — 12 changes`. The commit body lists every rule
  grouped by section, with any per-rule reasons attached.

### Notes

- Selection state survives between Previews of the same batch — you
  can adjust the list, hit Preview again to double-check, then Commit
  without re-doing your checkboxes or typed reasons.
- Excluded rows fade with a strikethrough so the context stays visible.
  You still see *what* you chose to skip, not just *that* you skipped
  something.

## v0.4.0-dev

Bigger Subscribe-side overhaul plus a handful of paper-cut fixes.
The headline change is that auto-sync can now react when a maintainer
removes or renames a rule — previously it only handled updates.

### New — Subscribe

- **Auto-deactivate when the maintainer removes a rule.** If you have
  **Auto** on for a rule and the maintainer pulls it from their repo,
  qui-sync flips that rule's on/off switch to *off* in your Qui on the
  next auto-sync. The rule itself stays in place — you can re-enable it
  manually if you disagree. Rules without Auto land in a new
  **Removed by maintainer** section with a per-row **Turn off now**
  button so the choice is yours.

- **Auto-create new rules as disabled.** When the maintainer adds a
  brand-new rule and Auto-sync is on, qui-sync now creates it in your
  Qui automatically — but turned off. Review it, then enable it in Qui
  when you're ready. qui-sync never enables a rule on its own.

- **Maintainer renames are handled smoothly.** Previously a rename
  looked like a "delete + create" pair; now your linked Qui rule just
  gets the new name (your trackers, intervals, and on/off state are
  preserved as always).

- **Excluded by you.** Uncheck a rule on the Plan tab — or pick
  "Skip this rule" from the dropdown — and it moves to its own
  **Excluded by you** section below the main list. Click **Include
  again** to bring it back. Your choices are saved immediately and
  survive every Pull.

- **Pure subscribers can pick a Qui instance.** Previously the
  "Apply to which Qui instance?" dropdown only listed instances
  configured on the Publish tab — useless if you only consume rules,
  never publish. Now it lists every instance on your Qui server.

- **Test connection works before Save.** The Test button now probes
  whatever's in the URL + API key fields right now, not the saved
  values. Verify a fresh Qui connection without committing it first.

- **Disconnect button.** Settings → Qui connection has a red
  **Disconnect** button that clears the saved URL + API key. Reset
  is renamed to **Discard changes** to match what it actually does
  (revert form edits, not remove the connection).

- **Friendlier subscription name.** The Name field in Add subscription
  accepts free-form text (e.g. *Prophet's Movies*). qui-sync derives
  a safe identifier (*prophets-movies*) and shows it live below the
  field so you see exactly what's stored.

### New — Publish

- **Hide archive folder from GitHub.** New checkbox in the Push to
  GitHub panel: when on, qui-sync adds `archive/` to `.gitignore` so
  the soft-delete history of removed rules stays local instead of
  going public.

- **Rename cleanup.** Renaming a rule in Qui no longer leaves the old
  filename orphaned in the share-repo. Next Commit export removes the
  old file (timestamped backup goes to `/data/backups/` first).

### Fixed

- Add export instance modal opens from the Publish tab regardless of
  which tab you were on. Previously the modal markup lived inside the
  Settings section, so clicking the button on Publish appeared to do
  nothing.

- Test connection now reports the count of instances on your Qui
  server, not the count you've added as export instances locally.
  A fresh Qui with three qBit instances no longer reports "0 found".

### Internal

- Auto-sync no longer silently overwrites your private Qui rules when
  a maintainer pushes a rule with the same name. Brand-new repo rules
  go through `create_new` only; match-by-name update_existing requires
  state (you must have applied that link at least once).

## v0.3.0

User accounts, multiple backup schedules, and a simpler Subscribe flow.
Tabs were renamed to make the actions clearer.

### New

- **First-run setup.** The first time you open qui-sync after updating,
  you'll create an admin user. Log in once per browser after that.
  LAN clients still bypass by default.

- **Multiple backup schedules.** Add as many as you want — e.g. "TV
  nightly" every day at 03:00 plus "Weekly full" every Sunday on every
  instance. Each has its own name, instances, schedule, and retention.

- **Simpler Subscribe.**
  - Pick the Qui instance once when you add the subscription —
    Plan and Apply use it without re-asking.
  - **Look up what's in this repo** finds the available folders for
    you so you don't have to type a category name.
  - **Match by name** auto-links every repo rule to your matching Qui
    rule (case-insensitive). One click for large imports.
  - **Set all to Create new** if you'd rather start fresh.

- **Migration restore.** Restoring a backup to a *different* Qui
  instance is now flagged clearly so you know it's a migration, not a
  same-instance recovery.

- **Tabs renamed.** Export → **Publish**. Sync → **Subscribe**.
  Backup is the default landing tab.

### Changed

- **Backups don't catch up after a restart.** If the container was down
  at the scheduled time, that slot is skipped (standard cron). Earlier
  versions ran the missed slot immediately on the next start.

- **Old config upgrades automatically.** Your existing `backup:` block
  becomes the first entry in the new schedule list with your retention
  preserved. Migrated schedules start disabled — open the Backup tab,
  edit "Default backup", and set when it should run.

### Fixed

- AutoSync toggle now persists when turned off (was silently ignored).
- Plan view no longer shows "Create new" while an Action is set to
  Update.
- Backup list no longer offers interrupted snapshots as restorable.
- Saving two different settings at the same time doesn't lose either
  change anymore.
