"""mk-go ↔ Mastodon: an edit of a local note reaches Mastodon as an edit (#4320).

Mastodon は Note の `updated` が保存済みの編集日時より新しい Update だけを編集として
扱う。`updated` の無い Update は、引用の承認や投票数のような付随情報の更新として
扱い、本文を差し替えない。編集した投稿の本文と編集日時が Mastodon に届くことを、
本物の Mastodon で確かめる。
"""

from __future__ import annotations

import uuid

from conftest import MASTODON_DOMAIN
from conftest_base import poll_until


def _note_url(mkgo, note_id: str) -> str:
    return f"{mkgo.base_url}/notes/{note_id}"


def test_edit_reaches_mastodon(mkgo, mastodon):
    # alice@mastodon を宛先に入れて、Create と Update を alice の inbox に届ける
    # (フォロワーがいなくても届く)。メンションを解決できるように先に引いておく。
    poll_until(
        lambda: mkgo.users_show("alice", MASTODON_DOMAIN),
        timeout=90, interval=3, desc="mk-go resolves alice@mastodon",
    )
    marker = uuid.uuid4().hex
    note = mkgo.create_note(f"@alice@{MASTODON_DOMAIN} before {marker}")["createdNote"]
    status = poll_until(
        lambda: mastodon.resolve_status(_note_url(mkgo, note["id"])),
        timeout=90, interval=3, desc="Mastodon resolves the mk-go note",
    )
    assert status.get("edited_at") is None, status

    mkgo._api("notes/update", {"noteId": note["id"], "text": f"@alice@{MASTODON_DOMAIN} after {marker}"})

    def edited():
        s = mastodon.status(status["id"])
        return s if s.get("edited_at") and f"after {marker}" in (s.get("content") or "") else None

    got = poll_until(edited, timeout=90, interval=3, desc="Mastodon shows the edit")
    assert f"before {marker}" not in got["content"], got
