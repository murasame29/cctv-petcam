# api-server

[開発機用の起動手順](../../local/README.md)

- GET /api/recordings は from と to（RFC 3339、最大24時間）の範囲と重なるケージの録画を時刻順に返す。
- GET /api/play.m3u8 は同じ条件でHLSプレイリストを生成する。
- GET /media/{key} は録画ボリュームからTSを配信する。
- POST /cage/whep と DELETE /cage/whep/{session} はローカルのMediaMTXに転送する。
