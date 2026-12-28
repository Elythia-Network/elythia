#!/usr/bin/env python3
"""Judges a schemathesis run (#4118) and summarizes it as Markdown.

Reads the newest NDJSON report under out/report/ and splits the failures into
the ones listed in known.tsv and the rest. Exits 1 when a failure is not listed,
when the run did not finish properly, when it tested fewer operations than
MIN_OPERATIONS or got a 2xx from fewer than MIN_SUCCESSES, or when known.tsv has
a malformed or dead row.
"""

import base64
import collections
import glob
import itertools
import json
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))

# 外す一覧を除いて約 500 の口を叩く (2026-11-10)。抽出や起動が壊れて口を叩かなかった
# 実行を、失敗が無い実行と取り違えないための下限。口を絞って回すときは
# SCHEMATHESIS_MIN_OPERATIONS で下げる
MIN_OPERATIONS = int(os.environ.get("SCHEMATHESIS_MIN_OPERATIONS", "400"))

# 2xx を返した口の下限。12 月 26 日の実行では 280。401 と 403 は全部の口が宣言しているので、
# token が効かなくなって全部が 401 でも、失敗は 1 つも出ない。口を絞ると一緒に下がる
MIN_SUCCESSES = min(200, MIN_OPERATIONS)

# 口を叩けなかった印のうち、Summary に並べる数
MAX_BROKEN = 10

CHECK_TITLES = {
    "not_a_server_error": "5xx",
    "status_code_conformance": "宣言に無い status",
    "response_schema_conformance": "応答が宣言の型に合わない",
}

KNOWN_COLUMNS = ("エンドポイント", "検査", "status", "内容", "理由")


def text(b64):
    """Decodes a base64 body of the report."""
    if not b64:
        return ""
    return base64.b64decode(b64).decode("utf-8", "replace")


def error_code(status, body):
    """Returns the error code of an error response, or an empty string.

    Covers both the Misskey shape ({"error": {"code": ...}}) and the Fastify one
    ({"code": ..., "error": "Bad Request"}).
    """
    if status is None or status < 400:
        return ""
    try:
        parsed = json.loads(body)
    except ValueError:
        return ""
    if not isinstance(parsed, dict):
        return ""
    error = parsed.get("error")
    code = error.get("code") if isinstance(error, dict) else parsed.get("code")
    return code if isinstance(code, str) else ""


def describe(status, body, message):
    """Returns the one-line text that the fourth column of known.tsv is matched against.

    It is the error code if the response has one, otherwise the first line of the
    failure message, prefixed with the schema the value was validated against.
    """
    code = error_code(status, body)
    if code:
        return code
    # splitlines は U+2028 などでも切る。message には応答の値がそのまま入る
    first = (message or body).split("\n", 1)[0]
    schema = re.search(r"^Schema at (\S+):$", message or "", re.MULTILINE)
    if schema:
        return f"{schema.group(1)}: {first}"
    return first


def expand(pattern):
    """Yields the pattern once per combination of its (a|b) alternatives."""
    parts = re.split(r"\(([^()]*)\)", pattern)
    choices = [part.split("|") if i % 2 else [part] for i, part in enumerate(parts)]
    for combination in itertools.product(*choices):
        yield "".join(combination)


def load_known(path, api_paths):
    """Reads known.tsv and returns its rows and the problems found in it."""
    rows, problems = [], []
    with open(path, encoding="utf-8") as f:
        for number, line in enumerate(f, 1):
            line = line.rstrip("\n")
            if line.startswith("#") or not line.strip():
                continue
            columns = line.split("\t")
            where = f"known.tsv の {number} 行目"
            if len(columns) != len(KNOWN_COLUMNS) or not all(c.strip() for c in columns):
                problems.append(f"{where}: {'・'.join(KNOWN_COLUMNS)} の {len(KNOWN_COLUMNS)} 列をタブで区切って全部書く")
                continue
            endpoint, check, status, detail, reason = columns
            if check not in CHECK_TITLES:
                problems.append(f"{where}: 知らない検査 `{check}`")
                continue
            if not re.fullmatch(r"[1-5]\d\d", status):
                problems.append(f"{where}: status `{status}` が 3 桁の数でない")
                continue
            try:
                endpoint_re = re.compile(f"/(?:{endpoint})")
                detail_re = re.compile(detail, re.DOTALL)
                # 選択肢ごとに見る。(a|b) の b だけが改名や削除で無くなっても、行ごとの照合では
                # a が当たるので気付けない
                dead = [e for e in expand(endpoint) if not any(re.fullmatch("/" + e, p) for p in api_paths)]
            except re.error as e:
                problems.append(f"{where}: 正規表現が読めない ({e})")
                continue
            if dead:
                problems.append(f"{where}: /api.json のどの path にも当たらない: `{'`・`'.join(dead)}`")
                continue
            rows.append({"number": number, "endpoint": endpoint, "check": check, "status": int(status), "detail": detail,
                         "reason": reason, "endpoint_re": endpoint_re, "detail_re": detail_re, "hits": 0})
    if not rows and not problems:
        problems.append("known.tsv に行が無い")
    return rows, problems


def read_run(out):
    """Reads the newest report.

    Returns the operations that got a response, those that got a 2xx, the
    failures, the denials and the problems.
    """
    operations, succeeded = set(), set()
    failures = []
    # 401/403 が急に増えたら、検査に使う管理者が途中で締め出された (token の失効、凍結、ロールの
    # ポリシー) かもしれない。設定で使えない口も 403 を返すので、数を出すだけにする
    denied = collections.Counter()
    problems = []

    # schemathesis は失敗が 1 つでもあると 1 で終わるので、0 と 1 はどちらも最後まで動いた印。
    # 2 は設定や内部の誤り、130 は中断
    exit_code = None
    try:
        with open(os.path.join(out, "exit-code"), encoding="utf-8") as f:
            exit_code = f.read().strip()
    except OSError:
        problems.append("schemathesis を最後まで動かしていない (out/exit-code が無い)")
    if exit_code not in (None, "0", "1"):
        problems.append(f"schemathesis が終了コード {exit_code} で終わった")

    reports = sorted(glob.glob(os.path.join(out, "report", "*.ndjson")))
    if not reports:
        problems.append("schemathesis の報告が無い (out/report/*.ndjson)")
        return operations, succeeded, failures, denied, problems

    finished = False
    broken = collections.Counter()
    with open(reports[-1], encoding="utf-8") as f:
        for number, line in enumerate(f, 1):
            try:
                event = json.loads(line)
            except ValueError:
                problems.append(f"報告の {number} 行目が JSON として読めない (途中で切れている)")
                break
            # サーバーが落ちた、接続が切れた、入力を作れなかった、など。口を叩けていないので、
            # 失敗が無かったことにはならない
            for name in ("NonFatalError", "FatalError", "Interrupted"):
                if name in event:
                    info = event[name].get("value") or event[name].get("exception") or {}
                    message = info.get("message") if isinstance(info, dict) else info
                    first = str(message or "").split("\n", 1)[0][:200]
                    broken[f"{name} {event[name].get('label') or ''}: {first}"] += 1
            if "EngineFinished" in event:
                finished = True
                reason = event["EngineFinished"].get("stop_reason")
                if reason != "completed":
                    problems.append(f"schemathesis が途中で止まった ({reason})")
            scenario = event.get("ScenarioFinished")
            if not scenario:
                continue
            recorder = scenario["recorder"]
            label = recorder["label"]
            if scenario.get("status") not in ("success", "failure", "skip"):
                broken[f"{label}: 結果が {scenario.get('status')}"] += 1
            interactions = recorder.get("interactions", {})
            for interaction in interactions.values():
                response = interaction.get("response")
                if not response:
                    broken[f"{label}: 応答が返らなかった要求がある"] += 1
                    continue
                status = response.get("status_code") or 0
                if status in (401, 403):
                    denied[status] += 1
                # 要求を 1 つも送らない段 (examples など) も、口の数だけ報告に並ぶ
                if label.startswith(("POST ", "GET ")):
                    operations.add(label)
                    if 200 <= status < 300:
                        succeeded.add(label)
            for case_id, checks in recorder.get("checks", {}).items():
                # stateful の段の失敗は、口ではなく "Stateful tests" の label にまとめられる。
                # どの口で落ちたかが表から読めるよう、その case の method と path で書く
                case = recorder.get("cases", {}).get(case_id, {}).get("value", {})
                if case.get("method") and case.get("path"):
                    method, path = case["method"], case["path"]
                else:
                    method, _, path = label.partition(" ")
                response = interactions.get(case_id, {}).get("response") or {}
                status = response.get("status_code")
                body = text((response.get("content") or {}).get("$base64"))
                for check in checks:
                    if check.get("status") != "failure":
                        continue
                    failure = (check.get("failure_info") or {}).get("failure") or {}
                    failures.append({"check": check["name"], "label": f"{method} {path}", "path": path,
                                     "status": status, "detail": describe(status, body, failure.get("message"))})
    if not finished:
        problems.append("報告に終わりの印 (EngineFinished) が無い")
    # サーバーが落ちると全部の口で出るので、最初に起きたものから少しだけ並べる
    lines = [f"{message} ({count} 回)" for message, count in broken.items()]
    problems.extend(lines[:MAX_BROKEN])
    if len(lines) > MAX_BROKEN:
        problems.append(f"ほか {len(lines) - MAX_BROKEN} 種類")
    # 失敗で終わったのに失敗を 1 つも読めないなら、報告の形が変わって抽出が空振りしている
    if exit_code == "1" and not failures and not problems:
        problems.append("schemathesis は失敗で終わったのに、報告から失敗を読めない")
    return operations, succeeded, failures, denied, problems


def cell(value):
    """Escapes a value for a table cell in a code span."""
    printable = "".join(c if c.isprintable() else "?" for c in str(value))
    return printable.replace("|", "¦").replace("`", "'")


def print_failures(title, groups, is_open):
    """Prints one table of failures grouped by check."""
    print(f"### {title} ({len(groups)})\n")
    for name in sorted({key[0] for key in groups}, key=lambda n: (list(CHECK_TITLES) + [n]).index(n)):
        rows = {key: value for key, value in groups.items() if key[0] == name}
        print(f"<details{' open' if is_open else ''}><summary>{CHECK_TITLES.get(name, cell(name))} ({len(rows)})</summary>\n")
        print("| 口 | status | 内容 | 回数 |\n|---|---|---|---|")
        for (_, label, status, _), (count, detail) in sorted(rows.items(), key=lambda r: tuple(map(str, r[0]))):
            print(f"| `{cell(label)}` | {status} | `{cell(detail[:240])}` | {count} |")
        print("\n</details>\n")


def main():
    """Prints the summary and returns the exit code."""
    out = os.path.join(HERE, "out")
    operations, succeeded, failures, denied, problems = read_run(out)
    if len(operations) < MIN_OPERATIONS:
        problems.append(f"叩いた口が {len(operations)} で、下限の {MIN_OPERATIONS} に届かない")
    if len(succeeded) < MIN_SUCCESSES:
        problems.append(f"2xx を返した口が {len(succeeded)} で、下限の {MIN_SUCCESSES} に届かない")
    rows = []
    try:
        with open(os.path.join(out, "api.json"), encoding="utf-8") as f:
            api_paths = list(json.load(f)["paths"])
    except (OSError, ValueError, KeyError) as e:
        problems.append(f"out/api.json を読めない ({e})")
    else:
        rows, row_problems = load_known(os.path.join(HERE, "known.tsv"), api_paths)
        problems.extend(row_problems)

    # **全部の失敗を照らす。** 口と検査ごとに最初の 1 つだけを見ると、一覧にある失敗の後ろに、
    # 同じ口の新しい失敗が隠れる
    unknown, known = {}, {}
    for failure in failures:
        matched = [row for row in rows
                   if row["check"] == failure["check"] and row["status"] == failure["status"]
                   and row["endpoint_re"].fullmatch(failure["path"]) and row["detail_re"].fullmatch(failure["detail"])]
        for row in matched:
            row["hits"] += 1
        # 応答の値は毎回違うので、値を除いた形で 1 行にまとめる
        shape = re.sub(r"^((?:/\S+: )?).* (is (?:not )?valid under .*)$", r"\1\2", failure["detail"], flags=re.DOTALL)
        key = (failure["check"], failure["label"], failure["status"], shape)
        groups = known if matched else unknown
        count, detail = groups.get(key, (0, failure["detail"]))
        groups[key] = (count + 1, detail)

    print("## /api.json から入力を作る検査 (schemathesis)\n")
    if problems:
        print("### 検査として成り立っていないところ\n")
        for problem in problems:
            print(f"- {problem}")
        print()
    print(f"叩いた口: {len(operations)} (2xx を返した口: {len(succeeded)})、一覧 (known.tsv) に無い失敗: {len(unknown)} 組、一覧にある失敗: {len(known)} 組\n")
    if denied:
        print(f"401/403 の応答: {dict(denied)}。設定で使えない口も 403 を返す。急に増えたら、検査に使う管理者が途中で締め出されていないかを見る\n")
    print_failures("一覧に無い失敗", unknown, True)
    print_failures("一覧にある失敗", known, False)
    unused = [row for row in rows if not row["hits"]]
    print(f"<details><summary>今回当たらなかった known.tsv の行 ({len(unused)})</summary>\n")
    if unused:
        # 入力は乱数なので、当たらない回があるのは普通。何週も続けて当たらない行は、直って要らなく
        # なっていないかを見る
        print("| 行 | エンドポイント | 検査 | status | 内容 |\n|---|---|---|---|---|")
        for row in unused:
            print(f"| {row['number']} | `{cell(row['endpoint'])}` | {row['check']} | {row['status']} | `{cell(row['detail'])}` |")
    print("\n</details>\n")
    return 1 if unknown or problems else 0


if __name__ == "__main__":
    sys.exit(main())
