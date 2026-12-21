"""MkDocs hooks for the cocon docs site (mkdocs.yml, docs/meta/maintenance.md).

docs/ is written to be read on GitHub, so it links freely into the rest of the
repository (../../deploy/compose/README.md, ../../internal/...). The site only
contains docs/, so:

- on_page_markdown rewrites every Markdown link whose target lies outside
  docs/ to its GitHub URL (blob for files, tree for directories), keeping
  the #fragment. Links inside docs/ are left to MkDocs, which checks them
  (mkdocs build --strict fails on a broken one).
- on_config expands a nav entry that names a directory ("decisions/") into
  its Markdown files, titled from their front matter, so the nav cannot
  drift from the files that maat sync indexes.
"""

from __future__ import annotations

import os
import re

import yaml

REPO_BLOB = "https://github.com/UemitCebi/cocon/blob/main/"
REPO_TREE = "https://github.com/UemitCebi/cocon/tree/main/"

# [text](target "title") and [text]: target reference definitions. The target
# is the first run of non-space characters; angle-bracket targets are rare in
# docs/ and left alone.
INLINE = re.compile(r"(\]\()([^)\s<>]+)((?:\s+\"[^\"]*\")?\))")
REFDEF = re.compile(r"^(\s{0,3}\[[^\]]+\]:\s+)(\S+)", re.MULTILINE)
FENCE = re.compile(r"^(\s*)(```|~~~)")

_docs_dir = ""
_repo_root = ""


def _outside_url(page_src: str, target: str) -> str | None:
    """The GitHub URL for a relative link that leaves docs/, else None."""
    if re.match(r"^[a-z][a-z0-9+.-]*:", target, re.I) or target.startswith(("#", "/")):
        return None
    path, _, frag = target.partition("#")
    if not path:
        return None
    page_dir = os.path.dirname(os.path.join(_docs_dir, page_src))
    abs_path = os.path.normpath(os.path.join(page_dir, path))
    if abs_path == _docs_dir or abs_path.startswith(_docs_dir + os.sep):
        return None
    rel = os.path.relpath(abs_path, _repo_root).replace(os.sep, "/")
    if rel.startswith(".."):
        return None  # outside the repository: leave it, MkDocs will warn
    base = REPO_TREE if os.path.isdir(abs_path) else REPO_BLOB
    url = base + ("" if rel == "." else rel)
    return url + ("#" + frag if frag else "")


def _rewrite(line: str, page_src: str) -> str:
    def inline(m: re.Match) -> str:
        url = _outside_url(page_src, m.group(2))
        return m.group(0) if url is None else m.group(1) + url + m.group(3)

    return INLINE.sub(inline, line)


def on_page_markdown(markdown: str, page, config, files, **kwargs) -> str:
    src = page.file.src_uri
    out, fence = [], None
    for line in markdown.split("\n"):
        m = FENCE.match(line)
        if m:
            if fence is None:
                fence = m.group(2)
            elif m.group(2) == fence:
                fence = None
            out.append(line)
            continue
        out.append(line if fence else _rewrite(line, src))
    text = "\n".join(out)

    def refdef(m: re.Match) -> str:
        url = _outside_url(src, m.group(2))
        return m.group(0) if url is None else m.group(1) + url

    return REFDEF.sub(refdef, text)


def _front_matter_title(path: str) -> str | None:
    with open(path, encoding="utf-8") as f:
        text = f.read()
    if text.startswith("---\n"):
        end = text.find("\n---", 4)
        if end > 0:
            try:
                meta = yaml.safe_load(text[4:end]) or {}
            except yaml.YAMLError:
                # maat reads front matter more leniently than YAML (a summary
                # with ": " unquoted); fall back to the title line.
                m = re.search(r"^title:\s*(.+)$", text[4:end], re.MULTILINE)
                meta = {"title": m.group(1).strip().strip("'\"")} if m else {}
            if isinstance(meta, dict) and meta.get("title"):
                return str(meta["title"])
    m = re.search(r"^# (.+)$", text, re.MULTILINE)
    return m.group(1).strip() if m else None


def _expand(entries, exclude: set[str]):
    out = []
    for entry in entries:
        if isinstance(entry, dict):
            (title, value), = entry.items()
            if isinstance(value, list):
                out.append({title: _expand(value, exclude)})
            elif isinstance(value, str) and value.endswith("/"):
                out.append({title: _dir_entries(value, exclude)})
            else:
                out.append(entry)
        elif isinstance(entry, str) and entry.endswith("/"):
            out.extend(_dir_entries(entry, exclude))
        else:
            out.append(entry)
    return out


def _dir_entries(rel_dir: str, exclude: set[str]):
    abs_dir = os.path.join(_docs_dir, rel_dir)
    items = []
    for name in sorted(os.listdir(abs_dir)):
        rel = rel_dir + name
        if not name.endswith(".md") or rel in exclude:
            continue
        title = _front_matter_title(os.path.join(abs_dir, name)) or name[:-3]
        # The directory's README is its overview: first, under its own title.
        items.insert(0, {title: rel}) if name == "README.md" else items.append({title: rel})
    return items


def on_config(config, **kwargs):
    global _docs_dir, _repo_root
    _docs_dir = os.path.normpath(config["docs_dir"])
    _repo_root = os.path.dirname(_docs_dir)
    exclude = set(config.get("extra", {}).get("nav_exclude", []))
    if config.get("nav"):
        config["nav"] = _expand(config["nav"], exclude)
    return config
