# netdevs

ローカルネットワーク上のデバイス列挙（UDP + ARP 並行スキャン / SSE ストリーミング / `sc` キャッシュ）および Known デバイス管理を行う WebUI ツールです。

## Arcane での運用手順

1. GitHub リポジトリ（`main` ブランチ）にプッシュすると、GitHub Actions (`.github/workflows/docker.yml`) が `linux/amd64` / `linux/arm64` イメージをビルドして `ghcr.io/luke256/netdevs:latest` にプッシュします。
2. リポジトリが Private の場合は、GitHub Packages の設定からパッケージを Public にするか、Arcane 側に GHCR の認証情報（`read:packages` 権限を持つ PAT）を登録してください。
3. Arcane で新しいスタックを作成し、`compose.yaml` の内容を貼り付けてデプロイします。
   - **重要**: ホスト側の LAN インターフェースの ARP テーブル（netlink）を参照するため、`network_mode: host` が必須です。
   - ポートを変更したい場合は `NETDEVS_ADDR`（例: `:18080`）を変更してください。

## 環境変数

| 変数名 | デフォルト値 | 説明 |
| --- | --- | --- |
| `NETDEVS_ADDR` | `:8080` | HTTP リッスンアドレス |
| `NETDEVS_DB` | `/data/data.db` (CLI時は `data.db`) | SQLite DB パス |
| `NETDEVS_SUBNET` | `192.168.10.0/24` | スキャン対象 IPv4 CIDR |
| `NETDEVS_CACHE_TTL` | `30s` | `sc` スキャンキャッシュ TTL |
| `NETDEVS_UDP_INTERVAL` | `5ms` | UDP プローブ送信間隔 |
| `NETDEVS_POLL_INTERVAL` | `200ms` | ARP ポーリング間隔 |
