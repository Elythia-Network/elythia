# syntax=docker/dockerfile:1.7
#
# `# syntax=` directive は BuildKit の RUN --mount=type=cache を有効に
# するために必須 (#432)。ローカル `docker build` でも CI (GitHub Actions
# runner) でも default frontend が 1.5+ になる現代では `1.7` で問題なし。

# Stage 1: Build Go binary
#
# patch version まで固定する。`golang:1.27-alpine` のような floating tag は
# 「いつ pull したか」でリリースに入る標準ライブラリの patch が変わるため、
# 「この image は stdlib の既知脆弱性を含まない」を再現可能な形で言えない。
# go.mod の `go` directive と揃えること (govulncheck は go.mod 側を見るので、
# ここだけ古いと CI が緑のまま脆弱な binary が出る)。
#
# **base image は tag と digest を併記する。** patch version の tag でも付け
# 替えは起きる (公式 image は同じ tag を alpine の更新などで publish し直す)
# ので、tag だけだと「どの builder で作ったか」を再現できない。digest があると
# BuildKit は digest で pull する。tag は読む人向けと CI の版照合用に残す。
# 更新は dependabot (`.github/dependabot.yml` の `docker`) が digest ごと上げる。
#
# **builder は glibc の trixie にする (#4468)。** バイナリは libwebp を dlopen する
# ので動的リンクになり、Go のリンカは builder の libc の動的リンカ (alpine なら musl)
# を埋め込む。実行用の distroless/base は glibc なので、alpine で作ると起動できない。
# git (go mod download 時の private module fetch に使う) は golang の trixie image に入っている。
FROM golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c AS builder

WORKDIR /app

COPY go.mod go.sum ./
# go module cache を BuildKit cache mount に乗せると、再ビルド時の
# `go mod download` が依存に変更が無ければ no-op で済む (#432)。
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY . .

# frontend/ (#3379 で本体へ取り込んだ) の静的アセットが runtime stage の COPY 対象に
# なるので、build context に入っているか先に確かめる。.dockerignore を広げすぎた
# ときに、COPY の not found より分かりやすい形で落とす。
RUN test -f frontend/assets/favicon.ico || \
    (echo "ERROR: frontend/assets is missing (incomplete checkout or .dockerignore)." && exit 1)

# twemojiは本家frontendがUnicode絵文字描画に使うSVG set。pnpm installで
# node_modulesに hoistされる前提 (make e2e-frontend-build等で install済み)。
# upstream 2026.5.2 #17381 で `@discordapp/twemoji/dist/svg` から
# `@misskey-dev/emoji-assets/built/twemoji` に asset path が移行。
RUN test -f frontend/node_modules/@misskey-dev/emoji-assets/built/twemoji/1f004.svg || \
    (echo "ERROR: twemoji assets not found (pnpm install not run?)." && \
     echo "Run: make e2e-frontend-build (installs frontend/ node_modules)" && exit 1)

# Go の build cache (`$GOCACHE` = /root/.cache/go-build) と module cache を
# BuildKit cache mount として永続化する。再ビルド時に変更の無いパッケージは
# 再コンパイルされずに layer 完成までが秒単位になる (#432)。
#
# CGO_ENABLED=0 + `-tags "nodynamic webpnative"` でビルドする (#619、#4468)。
# - CGO_ENABLED=0: cgo に依存するコードは無い。libwebp は purego (cgo を使わない
#   dlopen) で開く。
# - nodynamic: gen2brain/webp の purego 経由の libwebp を切り、WebP のデコードを
#   WASM (wazero) に固定する。外から来た画像のデコードを、ネイティブのコードに
#   読ませないため。
# - webpnative: WebP のエンコードだけを、実行用の image に入れた libwebp で行う
#   (internal/misc/webpenc)。WASM の約 3.8 倍速い。バイナリは静的ではなくなり、
#   glibc の動的リンカを要る。
#
# Video thumbnail 抽出は build tag ではなく外部 service (Misskey TS 互換の
# videoThumbnailGenerator API) への HTTP/UDS 呼び出しで実現するので、ここに
# ffmpeg バイナリを同梱する必要は無い (#637 M2)。
#
# ビルドした revision を埋め込む (#2700)。**Dockerfile の
# 中では git を呼べない** — `.dockerignore` が `.git` を落とすのでコンテキストに
# リポジトリが入らない。渡し忘れたときは空のまま埋まり、/about-elythia 側が
# 「不明」として表示を省く。
#
# plugins/ に置かれたプラグインをビルドに取り込む (#2480)。生成物は gitignore
# されているので、ここで生成しないと **image だけプラグイン無しになる** (手元で
# make plugins を実行済みなら COPY で入るが、それに依存すると再現性が無い)。
# プラグインが 1 つも無ければ何も生成せず、素の go build と同じになる。
ARG MKGO_COMMIT=
ENV REVISION_LDFLAGS="-X github.com/elythia-network/elythia/internal/config.MkGoCommit=${MKGO_COMMIT}"

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOWORK=off go run ./tools/pluginbuild && \
    CGO_ENABLED=0 go build -tags "nodynamic webpnative" -trimpath -ldflags="-s -w $REVISION_LDFLAGS" -o /out/bin/elythia ./cmd/elythia && \
    ln -s elythia /out/bin/migrate && \
    CGO_ENABLED=0 go test -c -tags "nodynamic webpnative" -o /out/check/webpenc.test ./internal/misc/webpenc/

# Stage: backup (#3458)
#
# DB のバックアップを取る image。`docker build --target backup` で作る。本体の image
# (下の runtime) は distroless で pg_dump を持たないので、postgres の公式 image に
# elythia を足す。**pg_dump のメジャーバージョンを DB のサーバーと揃えるため**で、DB と
# 同じタグ (postgres:18-alpine) を digest で固定して使う (古い pg_dump は新しいサーバー
# から取れない)。
#
# builder とは別の stage でビルドする。builder は frontend/ の node_modules が無いと
# 落ちるが、バックアップの image に frontend は要らない。
#
# **こちらは alpine のまま、webpnative を付けずに静的なバイナリを作る (#4468)。**
# 実行用の postgres:18-alpine は musl で、glibc の動的リンカを持たない。バックアップは
# 画像をエンコードしないので、libwebp は要らない。
FROM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS backup-builder
RUN apk add --no-cache git
WORKDIR /app
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY . .
ARG MKGO_COMMIT=
ENV REVISION_LDFLAGS="-X github.com/elythia-network/elythia/internal/config.MkGoCommit=${MKGO_COMMIT}"
# プラグインも本体と同じく組み込む。設定ファイルの plugins: の節を本体と同じ
# 意味で読むため (pluginembed-check も全ての builder に求めている)。
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOWORK=off go run ./tools/pluginbuild && \
    CGO_ENABLED=0 go build -tags nodynamic -trimpath -ldflags="-s -w $REVISION_LDFLAGS" -o /out/bin/elythia ./cmd/elythia

# digest で固定する (理由は builder と同じ)。DB のサーバーの版を上げたら、ここも
# 同じか新しい版へ上げる。マイナー版でも、DB のサーバーより古いと、確かめるときに
# dump を使い捨ての PostgreSQL へ戻せないことがある (#4152、docs/backup.md)。
FROM postgres:18-alpine@sha256:160c9d77c84f677c94b26bd4756374f9e5a482a2d225b727776e4d8ad864bf58 AS backup
# pg_bigm を入れておく。UDS の構成の DB (deploy/postgres-bigm) は pg_bigm 入りで、
# CREATE EXTENSION した DB の dump を戻すには、戻す側にも拡張が要る。verify (#3459) は
# この image の中で使い捨ての PostgreSQL に戻すので、無いと CREATE EXTENSION pg_bigm で
# 落ちる。入れるだけなら、使わない DB の dump にも戻す処理にも影響しない。
# **版は deploy/postgres-bigm/Dockerfile と揃える** (同じ commit SHA)。
ARG PG_BIGM_COMMIT=735dceba0ecdd8ac1aaaaa207226a7102b6bbd71
# **base の既存のパッケージを上げる。** base を digest で固定しているので、公式の image が
# 作り直されるまで、base に入っている openssl・zlib などは古い版のままになる (apk add は
# 既に入っているものを上げない)。2026-11 には、固定した base の openssl が修正前の版で、
# alpine:3.24 は最新の digest でも同じだった。
# **この層は build cache に残る。** base の digest が変わらない限り、2 回目からは実行
# されない。新しく出た修正は、build cache を使わずに作り直すまで入らない。
RUN apk upgrade --no-cache
RUN apk add --no-cache --virtual .build-deps build-base curl icu-dev \
 && curl -fsSL "https://github.com/pgbigm/pg_bigm/archive/${PG_BIGM_COMMIT}.tar.gz" -o /tmp/pg_bigm.tar.gz \
 && tar xzf /tmp/pg_bigm.tar.gz -C /tmp \
 && make -C "/tmp/pg_bigm-${PG_BIGM_COMMIT}" USE_PGXS=1 with_llvm=no install \
 && rm -rf /tmp/pg_bigm* \
 && apk del .build-deps
COPY --from=backup-builder /out/bin/elythia /usr/local/bin/elythia
# verify (#3459) と restore (#3461) が、バイナリの同梱の migration の番号と比べる。
COPY --from=backup-builder /app/migration /app/migration
WORKDIR /app
# postgres の公式 image の entrypoint (initdb を走らせる docker-entrypoint.sh) は
# 使わない。サーバーを立てる image ではないため。root では動かさず、image に
# 元からある postgres (UID 70) で動かす。
USER postgres
ENTRYPOINT ["/usr/local/bin/elythia", "backup"]
CMD ["list", "-config", ".config/default.yml"]

# Stage: webp-libs (#4468)
#
# 実行用の image に入れる libwebp (と、それが使う libsharpyuv) を、distroless/base と
# 同じ Debian 13 (trixie) の公式パッケージから取り出す。パスはパッケージのまま
# (/usr/lib/<multiarch>/) にするので、動的リンカの既定の探索先に入る。BSD のライセンスの
# 表示 (/usr/share/doc/<パッケージ>/copyright) も一緒に入れる。
# エンコードにしか使わない (デコードは WASM と pure Go のまま。internal/misc/webpenc)。
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS webp-libs
RUN apt-get update && \
    apt-get install -y --no-install-recommends libwebp7 libsharpyuv0 && \
    mkdir -p /out && \
    dpkg -L libwebp7 libsharpyuv0 | grep -E '\.so|/usr/share/doc/.*/copyright$' | tar -cf - -T - | tar -xf - -C /out && \
    test -f /out/usr/share/doc/libwebp7/copyright && test -f /out/usr/share/doc/libsharpyuv0/copyright && \
    rm -rf /var/lib/apt/lists/*

# Stage 2: Runtime
#
# distroless/base-debian13 を採用 (#4468。それまでは distroless/static、#621)。
# バイナリは libwebp を dlopen するので glibc が要る。shell / pkg manager / wget /
# coreutils 等は持たない。ca-certificates / tzdata は distroless に同梱されている。
#
# 注意: distroless は shell も wget も持たないので、healthcheck は
# `/app/elythia healthcheck` で binary 自身に叩かせる (internal/cli/diag)。
# tests/dropin*/compose.mk.yml / tests/federation/compose.misskey.yml で使用。
#
# tag を省くと `latest` になり、いつ build したかで中身が変わる。builder と
# 同じく digest で固定する (distroless の更新は dependabot が digest ごと上げる)。
FROM gcr.io/distroless/base-debian13:latest@sha256:923cd61432dc06a56a66d41059814c462411d341c2e5aec92f3f281667a6dd69

COPY --from=webp-libs /out/ /

# **実行環境で libwebp を読めることを、ビルドの中で確かめる (#4468)。** 読めなくても
# Elythia は WASM に戻って動くので、COPY や soname が壊れても起動では気付けない。
# 確かめるテストのバイナリは bind mount で渡すので、image には残らない。
# **このため image は amd64 と arm64 でしか作れない。** ほかの arch では webpnative の
# コードが入らず、確かめるテストのフラグが無いので、ビルドが落ちる。
RUN --mount=type=bind,from=builder,source=/out/check,target=/check \
    ["/check/webpenc.test", "-webpenc.require-native", "-test.run", "^TestNative", "-test.count=1"]

WORKDIR /app

# 実行バイナリは elythia 1 つ (#3394)。サーバー・migration・後始末バッチを
# サブコマンドで呼び分ける。runtime は distroless で shell が無いので、バッチは
# command を差し替えた使い捨てコンテナで流す (#2706)。
#   docker compose run --rm --no-deps app backfill remote-host -dry-run
# `/app/migrate` は `elythia` への symlink。古い compose の migrate サービス
# (`entrypoint: ["/app/migrate"]`) のまま新しい image を pull した運営者の migration を
# 止めないための、D11 の期限付きの例外 (2.x の間だけ。3.0 で撤去)。elythia は
# この名前で起動されると、以前の flag のまま migrate として動く (internal/cli)。
# **ディレクトリごと COPY する。** 単独のファイルとして COPY すると symlink が辿られ、
# バイナリの実体がもう 1 つ image に入る (実測)。
COPY --from=builder /out/bin/ /app/
# `docker exec <container> elythia backfill <名前>` のように、パス無しで呼べるように
# する (設計 R7)。distroless は ENV で既存の PATH を参照できる shell を持たないので、
# 既定の PATH を書き下して先頭に /app を足す。
ENV PATH=/app:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
COPY --from=builder /app/migration /app/migration

# 本家のpackages/backend/assets (favicon / icons等) をimageに焼き込む。
# bind-mountなしでも /favicon.ico / /static-assets/* 等が serve できる
# (issue #346)。本家では packages/backend/assets にあり、本体では frontend/assets
# に置いている (#3379、設計 D3)。
COPY --from=builder /app/frontend/assets /app/static-assets
ENV MISSKEY_STATIC_DIR=/app/static-assets

# repo-level assets (ai.png等)。frontendが /assets/ai.png で参照する
# (mascotImageUrl のデフォルト)。本家の直下の assets/ を frontend/repo-assets に
# 置いている (issue #360、#3379)。
COPY --from=builder /app/frontend/repo-assets /app/repo-assets
ENV MISSKEY_REPO_ASSETS_DIR=/app/repo-assets

# twemoji SVG set (Unicode絵文字描画)。frontendが /twemoji/<codepoint>.svg
# で参照する。約18MB (issue #359)。upstream 2026.5.2 #17381 で
# `@misskey-dev/emoji-assets/built/twemoji` に asset path が移行した。
COPY --from=builder /app/frontend/node_modules/@misskey-dev/emoji-assets/built/twemoji /app/twemoji
ENV MISSKEY_TWEMOJI_DIR=/app/twemoji

# fluent-emoji PNG set。frontend が実績バッジ / notification icon を
# /fluent-emoji/<hex>.png で参照する。twemoji と同じ @misskey-dev/emoji-assets
# パッケージに含まれる (upstream 2026.5.2 #17381)。これが無いと実績バッジ等が
# 404 になる (deploy/uds/Dockerfile.mkgo では焼き込み済みだが main は欠落していた)。
COPY --from=builder /app/frontend/node_modules/@misskey-dev/emoji-assets/built/fluent-emoji /app/fluent-emoji
ENV MISSKEY_FLUENT_EMOJI_DIR=/app/fluent-emoji

# デフォルト設定ファイルをコピー (docker-compose でマウント上書き可能)。
# `.config/docker.yml` は gitignored で operator-local なので、image に
# 焼き込むのは `.example` 側 (placeholder 値を持つテンプレート)。
# 実際の運用では docker-compose の volume mount などで
# `/app/.config/default.yml` を上書きする想定。
COPY .config/docker.yml.example /app/.config/default.yml

EXPOSE 3000

# Misskey TS の Dockerfile が `useradd -u 991 -g 991 misskey` で UID/GID 991
# を採用しているので、drop-in 互換 (host volume `./files` の所有権が両者で
# 一致する) のため mk-go も同じ UID 991 で起動する (#621)。distroless
# には UID 991 の /etc/passwd エントリは無いが、mk-go は os/user.Current()
# を呼ばないので numeric UID で問題なく動く。`:nonroot` tag (UID 65532) は
# drop-in 互換を壊すので使わない。
USER 991:991

# ENTRYPOINT はバイナリだけにして、サブコマンドは CMD に置く。compose の
# command を差し替えるだけで migrate や backfill を同じ image で流せる。
ENTRYPOINT ["/app/elythia"]
CMD ["serve", "-config", ".config/default.yml"]
