# qui-sync: How-To Guide

Detailed walkthrough of every feature. For a quick overview, see [README.md](../README.md).

---

## Table of Contents

1. [First-Time Setup](#first-time-setup)
2. [Publish: Sharing Your Automations](#publish)
3. [Subscribe: Importing Someone Else's Automations](#subscribe)
4. [Backup & Restore](#backup--restore)
5. [Common Scenarios](#common-scenarios)

---

## First-Time Setup

### 1. Install the container

**Unraid:** Place `my-qui-sync.xml` in `/boot/config/plugins/dockerMan/templates-user/`. Go to Docker → Add Container → select qui-sync from the template dropdown. Click Apply.

**Docker:** 
```bash
docker run -d --name qui-sync \
  -p 6070:6070 \
  -e PUID=99 -e PGID=100 \
  -v /path/to/appdata/qui-sync:/config \
  -v /path/to/appdata/qui-sync/data:/data \
  ghcr.io/prophetse7en/qui-sync:dev
```

### 2. Open the web UI

Go to `http://<your-server-ip>:6070` in your browser.

You'll see a yellow "Setup needed" banner in Settings. That's expected, because you haven't connected to Qui yet.

### 3. Connect to Qui

1. Go to the **Settings** tab.
2. Under **Qui connection**, enter:
   - **URL:** Your Qui server URL (e.g. `http://192.168.1.100:7476`). No trailing slash.
   - **API key:** Your **full API key** from Qui → Settings → API Keys. **Not** a Client Proxy key. Those have limited permissions and will fail when qui-sync tries to create or update rules.
     In Qui 1.38 and newer you choose what a key may do. qui-sync needs at least **Instances: Read** and **Automations: Write**. Leave the key open to all instances if you back up or share Global rules, because Qui does not give Global rules to a key that is limited to certain instances.
3. Click **Save**.

### 4. Add your Qui instances

On the Publish tab, under **Published instances**:
1. Click **+ Add instance**.
2. Select a Qui instance from the dropdown (they're fetched live from Qui).
3. Give it a **folder name** (e.g. `movies`, `tv`, `misc`). This becomes the subfolder in your share-repo.
4. Click **Add**.
5. Repeat for each instance you want to manage.

### 5. Set up git push (optional, for sharing)

If you want to push your exported rules to GitHub:
1. Create a [fine-grained Personal Access Token](https://github.com/settings/tokens?type=beta) on GitHub with **Contents: Read and Write** permission on your share-repo.
2. In Settings → **Git push**, paste the token and click Save.

---

## Publish

Publish reads the automations in your Qui instances and saves them as versioned JSON files in a share repository. Other users can subscribe to your repo to import them.

### Understanding what gets exported

When you export a rule, qui-sync transforms it for sharing:

| Field | What happens | Why |
|---|---|---|
| `name` | Kept as-is | |
| `conditions` | Kept as-is | The actual rule logic |
| `sortOrder` | Kept (or overridden) | Maintainer sets the execution order |
| `intervalSeconds` | Kept as-is | How often Qui checks the rule |
| `trackerPattern` | Replaced with `"tracker_1"` | Your tracker list is personal; subscribers fill in their own |
| `trackerDomains` | Replaced with `["tracker.xyz"]` | Same reason |
| `enabled` | Stripped | Subscriber decides what to enable |
| `dryRun` | Stripped | Subscriber decides |
| `notify` | Stripped | Subscriber decides |
| `freeSpaceSource` | Stripped | Subscriber decides |
| `id`, `instanceId`, `createdAt`, `updatedAt` | Stripped | Server-internal |

**Exception:** Rules with `trackerPattern: "*"` (all trackers) keep the wildcard, because it's not personal data.

### Step-by-step: your first export

1. Go to the **Publish** tab.
2. You'll see your Qui instances listed. Click on one to expand it.
3. **Review the rules:**
   - Each rule has a checkbox. **Uncheck** any rules you don't want to share (private, experimental, etc.).
   - Excluded rules are never exported. The exclusion is remembered.
4. **Set priorities:**
   - The **Priority** column shows the execution order. Edit it to control the order subscribers receive your rules in.
   - If you change a priority, a ↺ reset button appears to revert to Qui's value.
5. **Rename the folder** (optional):
   - Click the blue `→ movies` badge to rename the repo folder for this instance. The folder is renamed on disk too.
6. Click **Preview** to see what would change:
   - `+ Added`: new rules not yet in the repo
   - `~ Updated (conditions, sortOrder)`: changed rules, with which fields differ
   - `R Renamed`: rules whose name changed in Qui
   - `⌫ Archived`: rules deleted from Qui. These move to `/data/repo/archive/<folder>/<Rule Name>.json` instead of being removed, so history stays visible on GitHub. Subscribers syncing from your repo never apply archived rules.
7. (optional) Fill in **Note for this export**, a short explanation of *why* the rules changed. The note becomes the top paragraph of today's entry in `CHANGELOG.md`, above the auto-generated rule list. One note per export; cleared automatically on success. The note lives in the UI field only; nothing is saved to disk until you click Commit export.
8. Click **Commit export** to write the changes:
   - Files are written to `/data/repo/<folder>/<Rule Name>.json`, the same layout used by community-maintained qui automation repos, so your repo is compatible with anyone else using qui-sync
   - A git commit is made automatically
   - Old versions are backed up to `/data/backups/`
   - CHANGELOG.md is updated, with your note at the top of today's entry if you provided one
   - Running Commit export again the same day REPLACES today's entry instead of stacking a second one, so the latest diff and latest note always win
9. (optional) **Fix a typo in your note.** After export, click **Edit note** below the diff. Rewrites today's note paragraph and creates a follow-up git commit (`qui-sync: update export note`) without re-running the export. Push when ready.

### An import file for people without qui-sync

Qui 1.38 and newer can import many rules from one file. qui-sync makes that file for you, so there is no script to run. You find it on the Publish tab under **Import file for Qui**, once you have shared some rules.

**What it does:** it reads the rules in your repository and divides them.

- Rules you share as Global go under **Global**.
- A rule that is the same in all your folders, for example in both `movies` and `tv`, also goes under **Global**, once.
- The rest stay under their own folder, in the order of their priority.
- Instances you have excluded are left out.

Click **Show how the rules are divided** to see where each rule ends up. A rule marked **(kept apart)** has the same name in another folder but is not the same rule, for example another number of days. If you expected it under Global, make the two alike and export again.

**How to share it:** click **Add to repository**, and then push. The file is called `qui-workflows.json`, and every export that changes something updates it. After a pull from GitHub, the panel says if the file is out of date, and **Update the file** fixes it. Or click **Download** and send it to someone.

**How people use it in Qui:**

1. Open Workflows, click **Import**, and choose the file.
2. Under **Where each part goes**, leave Global on Global, and pick an instance for each of the other parts. With a single instance, pick it for one of them and **Skip** the rest.
3. Import. All the rules come in turned off.
4. Replace `tracker_1` with your own trackers, check the rules, and turn them on.

In Qui, a rule on an instance wins over a Global rule, whatever their order. If one of your shared rules depends on running before another, check that they end up in the same place.

Import adds rules and never replaces any, so it is for starting out. Someone who already has your rules gets a second copy. To get updates, subscribe with qui-sync instead.

**To convert your own Qui to Global rules,** do not import the file, since you have the rules already. Use the list under **Show how the rules are divided** to find the candidates, and take them one at a time:

1. Open the rule on each instance in Qui and compare trackers, free space path, sorting and interval. The list cannot see all of these, because your own values are not in the shared files. If they differ, keep the rule on each instance.
2. If they are the same, use **Move to Global** on one instance, and add the other instances to the Global rule.
3. Use **Run dry-run now** on it, and turn it on.
4. Turn off the copies on the other instances. Delete them when the Global rule has worked for a while.

### Pushing to GitHub

After committing, the **Share-repo** panel shows your repo's sync status:

- **"In sync with remote"**: nothing to push
- **"2 commits ahead"**: you have changes ready to push

Below the status you'll find **Review changes before push**. This lists every rule that differs from the remote, grouped as:

- **Added**: new rules you are about to publish
- **Modified**: existing rules whose settings changed. Click a row to see exactly which fields differ (`sortOrder: 3 → 5`, `tags (added): [cross-seed]`).
- **Removed**: rules that exist on the remote but not locally. Pushing deletes them from the remote.

Click **Push to remote** when the list matches what you intend. Requires a push token configured in Settings.

### Verifying your GitHub token

In Settings, after pasting and saving your PAT, click **Validate stored token**. qui-sync asks GitHub who the token belongs to and shows the result inline:

- **"● Token valid (\<your-username\>)"**: push will succeed
- **"● GitHub rejected the token (401)"**: token is wrong, expired, or mistyped. Regenerate and paste again.
- **"● GitHub denied the request (403)"**: token is real but does not have write access to the target repo. Check that the fine-grained PAT has Contents: Read and Write scoped to the correct repository.

### Pulling from GitHub (accepting PRs)

If someone submitted a PR to your repo and you merged it:

1. The Share-repo panel shows **"1 behind remote"**.
2. Click **Pull from remote** to fetch the changes.
3. The files in `/data/repo/` are now updated.
4. Click **Preview**. Rules the pull changed are listed under **Changes on GitHub not in your Qui**.
5. For a changed or new rule, click **Take into my Qui** to write it into your Qui. Your trackers, on/off, dry run and notify settings stay as they are, and your Qui is backed up first.
6. For a rule deleted on GitHub, click **Stop sharing it**: qui-sync stops publishing it, and the rule stays in your Qui.
7. To keep your own version instead, tick **Publish mine** and click **Commit export**.

### First-time setup against an existing remote

If you are pointing qui-sync at a repo that already has rule files on GitHub (your fork, or a repo you migrated from elsewhere), the first Push can fail with `non-fast-forward` or `unrelated histories`. That is because qui-sync's fresh `git init` starts a separate history from what is already on the remote.

Click **Reset local to remote** on the Share-repo panel. This fetches the remote branch and replaces `/data/repo` with an exact copy, discarding the empty local init. After the reset:

1. Click **Preview**, then **Commit export**: your Qui rules are written on top of the remote content. Rules that differ on GitHub are listed under **Changes on GitHub not in your Qui** for you to decide.
2. Review changes: you now see only real differences between your Qui and the remote.
3. Push: sends just your changes, no history conflict.

The button is destructive (it throws away any local commits that are not on the remote), but on a first-time setup there are no meaningful local commits to lose.

### Excluding an entire instance

Click **Exclude instance** on the instance row. All rules from that instance are skipped during export, including any new rules added to Qui later. Click **Include instance** to reverse.

---

### Sharing Global rules

Qui 1.38 added Global rules, which can run on all your instances. To share them, go to the Publish tab and click **Share Global rules** on the Global rules row, first under Published instances. If your Qui is older than 1.38, a note under the list says so. Update Qui and click **Refresh**.

1. **Ask your subscribers to update first.** They need qui-sync v0.6.16 and Qui 1.38, or newer, to get the rules as Global rules. An older qui-sync adds them to a single instance, and sees a rule that moved as one removed and one new.
2. **Choose the rules.** The list opens with every Global rule included. Untick the ones you want to keep to yourself. A rule you already excluded on an instance stays excluded after you make it Global.
3. **Preview and commit** as usual. The rules go to the folder `global`, which is kept for them.

**What suits a Global rule?** Rules that mean the same everywhere, such as tagging torrents without hardlinks, removing unregistered torrents, or tagging by tracker. Rules that differ between movies and TV, like tiers, are often better kept on each instance. You can share both kinds in the same repo.

If a Global rule runs on only some of your instances, that choice is not shared, since your instances mean nothing in someone else's Qui. The preview lists such rules, so you can add a reason saying what the rule is for. A rule with a condition on one of your instances is not published at all.

When you use **Move to Global** in Qui on a rule you already share, the preview shows it under moved, for example `movies → global`. Subscribers then choose what happens to their copy. If you had set a priority for it in qui-sync, that does not come along, since Global rules have an order of their own.

**Stop sharing** leaves the Global rules out of later exports. The files stay in the repository until you delete them.

Your API key must not be limited to certain instances, or Qui does not give qui-sync the Global rules. While they are shared but cannot be read, Preview and Commit stop with an error and write nothing.

---

## Subscribe

Subscribe lets you import automations from someone else's shared repo into your own Qui instance.

### Key concept: the 3-layer merge

When you update an existing rule from a subscription, qui-sync does NOT blindly overwrite it. Instead:

1. **Layer 1 (Repo rule):** The shared automation's logic (conditions, tags, limits, name)
2. **Layer 2 (Your live Qui rule):** Your personal settings are preserved:
   - `trackerPattern` (your tracker list)
   - `trackerDomains` (your tracker domains)
   - `intervalSeconds` (your check interval)
   - `freeSpaceSource` (your free space setting)
   - `enabled` (whether you have it turned on)
   - `dryRun` and `notify`
3. **Layer 3 (Your overrides):** Sort order and any per-rule settings from the Plan view

**Result:** You get the maintainer's latest rule logic, but your personal setup is never touched.

### Step-by-step: subscribing to a repo

1. Go to the **Subscribe** tab.
2. Click **+ Add subscription**.
3. Fill in:
   - **Name:** A short label (e.g. `friends-movies`, `community-tv-rules`)
   - **URL:** The git repo URL (e.g. `https://github.com/someone/qui-automations.git`)
   - **Branch:** Usually `main`
   - **Auth:** Choose based on the repo:
     - **Public repo:** No auth needed
     - **SSH deploy key:** qui-sync generates a keypair. You paste the public key into the repo's Settings → Deploy keys (read-only). The private key stays on disk.
     - **Personal access token:** Paste a GitHub PAT with read access to the repo.
4. Click **Add**.

### Step-by-step: importing rules

1. **Expand** the subscription row.
2. Click **Pull** to fetch the latest from the repo.
3. Select which **Qui instance** to sync to from the dropdown. Rules the maintainer shares as Global rules go to your Global rules, whatever instance you pick. A subscription that holds only Global rules, such as one that follows the `global` folder, shows **Sync to: Global rules** instead and needs no instance.
4. Click **Plan** to preview.
5. The plan table shows every rule in the repo:
   - **Category filter:** Click `movies` / `tv` / `misc` to filter. Only filtered rules are applied.
   - **Action per rule:**
     - `CREATE` (green): new rule will be created in Qui, disabled by default
     - `UPDATE ⚠` (amber): existing Qui rule will be updated (logic only, your trackers preserved)
     - `SKIP` (gray): rule ignored
   - **Link dropdown:** For each rule, choose "Create new" or link to an existing Qui rule. qui-sync auto-suggests matches by name.
   - **Priority:** Edit the number to control execution order.
   - **Select all / Deselect all:** Bulk-toggle for the filtered rules.
6. Click **Apply selected** to execute:
   - Review the confirmation modal (shows create/update/skip counts)
   - Click Apply
   - New rules appear in Qui as disabled, so go to Qui UI to review and enable them
   - Updated rules have new logic but your trackers are untouched

### Global rules from a repo

Some rules in a repo can be shared as Global rules. In the plan they have a **Global** badge. They are added to the Global rules in your Qui instead of to the instance you picked, switched off like any other new rule. Check in Qui which of your instances a rule runs on before you turn it on.

**If your Qui is older than 1.38, or your API key is limited to certain instances,** the plan says so, and these rules wait. Click **Add to this instance instead** to use one on the instance you picked. That choice is remembered.

**If the maintainer makes a rule Global that you already have,** the plan shows **Now shared as Global** and leaves your rule alone until you choose:

- **Move to Global** moves your rule to Global in Qui, with your trackers and intervals, and updates it from the repo. If you had changed the rule in Qui, your version is kept and the next plan shows it as changed. Qui turns a rule off when it is moved, and newer versions of Qui let it run only on the instance it came from. Choose the instances in Qui, then turn it on.
- **Keep on my instance** leaves the rule where it is. Updates from the repo still reach it.
- If you had the same rule in two folders on one instance, the other one is listed under **Removed by maintainer** as **Left alone**. Auto-sync does not touch it. Turn it off there if the Global rule replaces it.
- **Use my Global rule** shows instead of Move to Global when you already have a Global rule by that name, for example because you moved it from another subscription first. It turns off the one on your instance and skips the rule here, so you do not end up with two. The trackers and intervals of your Global rule apply from then on. If your Global rule is set not to run on this instance, qui-sync changes nothing and tells you to add the instance in Qui first.

**If several rules moved at once,** a box above the list lets you answer for all of them: **Move all to Global** or **Keep all where they are**. Both show the rules by name before anything happens. Where you already have the Global rule, Move all to Global does the same as Use my Global rule.

**If you have the same rules on two instances,** for example movies and TV, move the first set, open the Global rules in Qui and add the second instance to them, and then plan and answer for the second one.

If you subscribe to one folder at a time, pick the `global` folder for one of the subscriptions to get new Global rules.

If a rule goes the other way, the plan shows **No longer shared as Global**, and **Keep as Global** lets it stay where it is with updates. Auto-sync waits for your choice in both cases.

### Auto-sync

After your first manual Apply, you can enable auto-sync per rule:

1. In the Plan table, the **Auto** column shows a checkbox per rule.
2. Check it to enable auto-sync for that rule (disabled until first manual Apply).
3. In Settings, set a **Pull interval** (e.g. every 6 hours).
4. The background worker will automatically:
   - Pull from the repo
   - Apply changes to rules marked Auto, after backing up your Qui
   - Leave alone any rule you changed in Qui: it is shown as changed in Qui in the plan, and you choose whether to keep your version or take the repo's
   - Create new rules from the repo in Qui, switched off, for you to review and enable
   - Log results to container stdout

---

## Backup & Restore

Full 1:1 snapshots of every automation in a Qui instance, including trackers, enabled state, and intervals. No stripping, no placeholders.

### Manual backup

Backup tab → click **Backup now** on an instance row. qui-sync writes a timestamped snapshot to `/data/backups-full/<instance-id>/<timestamp>/` with one JSON file per rule.

### Global rules

Qui 1.38 added Global rules, which belong to no instance and can run on all of them. They have their own row, **Global rules**, under Manual backup, and every schedule backs them up along with its instances. Snapshots go to `/data/backups-full/global/<timestamp>/`. The row does not show on an older Qui.

Global rules are restored as Global rules. They cannot be restored into a single instance, or the other way around. A rule that was on in the backup is turned on again, and it runs on the instances it ran on when the backup was taken.

If the row says **Not backed up**, qui-sync could not read the rules, and the row says why. Qui does not give Global rules to an API key that is limited to certain instances, so use a key without that limit. Schedules also report a failed backup until the key can read them.

**If you use Move to Global in Qui:**

- **Restoring an older backup** of the instance leaves that rule out and tells you, since it would otherwise exist both on the instance and as a Global rule. If you gave the Global rule a new name afterwards, qui-sync does not recognise it and creates the old rule on the instance again.
- **Publish** moves the rule's file to the `global` folder if you [share your Global rules](#sharing-global-rules). If you do not, it lists the rule under **made Global in Qui** and leaves the shared version in the repository as it is. Tick the rule to archive it.
- **If qui-sync cannot read your Global rules,** it cannot tell a moved rule from a deleted one. Publish then lists the rule under **deleted or made Global in Qui**, also unticked, and a restore creates the rule and warns you to look for duplicates.

### Scheduled backups

Settings tab → **Backup** panel:

- **Schedule**: how often the background worker snapshots every configured instance. Choose off / 6h / 12h / 24h / 3d / 7d. Default is off.
- **Retention days**: snapshots older than this are pruned after the next run. 0 = never delete, whatever Keep last N says.
- **Keep last N**: minimum number of snapshots kept per instance regardless of age. 0 = no minimum.
- **Gitignored**: keeps backups out of any git commits in the share-repo.

When both retention rules are set, they combine: a snapshot is pruned only when it is older than Retention days AND outside the Keep-last-N floor. This protects the most recent N from age-based eviction even if they're all ancient.

### Restore

Pick any backup from the Backup tab and restore it into the same or a different Qui instance. qui-sync backs up the target instance first. A rule that still exists there is replaced: matched by id and name when you restore into the instance the backup came from, otherwise by a name only one rule has. The rest are created. Where two rules share a name and cannot be told apart, the restore reports them and leaves them alone. All fields restore verbatim.

---

## Common Scenarios

### "I changed a regex in 20 rules and want to share the fix"

1. Edit the JSON files directly in `/data/repo/<folder>/` (use VSCode, find-and-replace).
2. Go to the Publish tab → Share-repo → Review changes → Push to remote.
3. Others who subscribe will see the changes on their next Pull → Plan → Apply.

### "Someone sent me a PR fixing a bug in my shared rules"

1. Review and merge the PR on GitHub.
2. Publish tab → Share-repo shows "1 behind remote".
3. Click **Pull from remote**, then **Preview**.
4. The fixed rule is listed under **Changes on GitHub not in your Qui**. Click **Take into my Qui**.
5. Your Qui now has the fix, with your trackers still intact.

### "I want to try someone's shared Qui automations"

1. Subscribe tab → Add subscription.
2. URL: the repo URL they shared with you.
3. Auth: Public repo (or SSH/token if private).
4. Pull → Plan → filter to the category you want → Apply.
5. All rules created disabled. Review in Qui, set your trackers, enable.

### "I want to use the same automations on two Qui instances"

1. Publish from Instance A and push to your share repository.
2. Subscribe tab → add a subscription with that repository's URL.
3. Pull → Plan against Instance B → Apply.
4. Instance B now has the same rules. Your trackers on B are preserved independently.

### "I messed up and want to revert a rule"

Old versions of every changed rule are kept in `/data/backups/` with date suffixes (e.g. `Tag Tier 1-2026-04-18.json`). You can copy a backup file back to `/data/repo/<folder>/`, click **Preview**, and take it into your Qui from **Changes on GitHub not in your Qui**. To put back the rules in Qui itself, restore a Qui backup from the Backup tab.

### "I want to go back to the previous version"

v0.6.16 saves its data in a new way that v0.6.15 and older cannot read. The first time it starts, it keeps your data from before the update as `consumer.state.json.v1.bak` and `maintainer.state.json.v1.bak` in `/data/state/`. You only have the files for the parts you use.

1. Stop the qui-sync container.
2. In `/data/state/`, rename `consumer.state.json` to `consumer.state.json.new`, and then copy `consumer.state.json.v1.bak` to `consumer.state.json`. Do the same for `maintainer.state.json`.
3. Change the image of the container to the version you want. Each version from v0.6.16 has its own tag, for example `ghcr.io/prophetse7en/qui-sync:0.6.16-dev`. v0.6.15 came before the tags, so use this address:
   `ghcr.io/prophetse7en/qui-sync@sha256:c8c0770d354307f8e90e4f368eaf7262977f78aff5474a1298c0e5dcb9fd74d1`
4. Start the container.

qui-sync is then as it was before the update. What you did in it afterwards is gone, for example new subscriptions. Going back does not change anything in Qui: rules you moved to Global stay there. v0.6.15 does not know them, so it can show such a rule as removed, with a new one beside it. Check the plan and untick those before you apply, and turn off **Auto** on them, or you get them twice.

To update again later, change the image back to `ghcr.io/prophetse7en/qui-sync:dev`.

### "Auto-sync updated a rule I didn't want changed"

1. Go to the Subscribe tab → expand the subscription → uncheck the **Auto** toggle for that rule.
2. In Qui, manually revert the change if needed.
3. The rule stays synced but now requires manual Apply for future updates.
