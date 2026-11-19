# Saved prototype

`plantemoji-prototype.html` is a copy of the interactive prototype the PRD refers to
(v8.1), downloaded on 2026-11-19 from https://www.jjwanyu.cn/plantemoji.html.

- SHA-256: `959827987474e883182b627367ed9294a5a18440d437607ba041e1e53417a177`
- It is reference material: 32 screens, their navigation, and the UI strings in five
  languages (416 keys per language).
- `make i18n-export` reads the strings out of this file into
  `server/seed/i18n/<locale>.json` with a small parser. The page's script is never run.
- To take a newer prototype: replace the file, run `make i18n-export`, review the diff of
  the JSON files, then `make seed`.

The PRD also cites a `DEVELOPER_HANDOFF.md` (screen list and navigation map). It was not
available when this was built; the screen list was taken from the prototype itself.
