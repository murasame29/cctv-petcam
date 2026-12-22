# 開発機用の1カメラ構成

WSLのリポジトリ直下で実行する。Docker Compose、Node.js 24、Python 3を使用する。

```sh
python3 local/setup.py
npm --prefix services/web ci
npm --prefix services/web run build
docker compose build recorder api
docker compose up -d --no-build
docker compose wait api
```

セットアップで認証情報を含まないRTSP URL、ユーザー名、パスワードを入力する。ローカルの .env にDBパスワード、local/mediamtx.yml にカメラの接続情報を保存する。どちらもGitの管理対象外とし、所有者だけが読み書きできるようにする。

[Petcam](http://127.0.0.1:18080/) を開く。Web UIとAPIはTCP 18080、WebRTCはTCP 18189をループバックで公開する。ローカル利用者向けの構成で、アプリへのログイン機能はない。MediaMTXがRTSPを取得し、録画Workerとライブ配信で共有する。カメラUIDは cage 固定。録画日時は日本時間で指定する。直近の録画は約10秒のセグメント確定と索引登録後に表示される。

録画はComposeのrecordingsボリュームへ保存する。30秒ごとにTSファイルの合計を確認し、既定で4096 MiBに達すると新しい録画を停止する。自動削除は行わない。上限は .env の RECORDING_LIMIT_MIB で変更し、docker compose up -d --no-build で反映する。

docker compose wait api はWSLの自動終了を防ぐための待機処理。停止するときは別のシェルで docker compose stop を実行する。再起動は docker compose up -d --no-build の後に docker compose wait api を実行する。
