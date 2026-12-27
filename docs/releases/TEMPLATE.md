# Release notes template

`docs/releases/vX.Y.Z.md` holds the highlights for a version.
`scripts/release-notes.ps1` uses them to build the GitHub release notes
(download table and an explanation of the other assets) and `CHANGELOG.md`
for MyGo's in-app update notes.

Keep it short and specific. Say what changed for the person using the app.

```markdown
### Highlights
- **The main change in one sentence.** What it does and why it matters.
- **Another visible improvement.** Avoid internal filenames unless someone would see them.
- **Fixes:** a short, readable summary of the bugs fixed.
```
