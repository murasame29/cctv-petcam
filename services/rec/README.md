# rec — RTSP録画

初期実装では、名前空間ごとにLeaseを獲得した1プロセスがCameraを5秒ごとに照合し、最大10台を各1系統で録画する。Cameraの削除、recording.enabledの無効化、URLや認証情報の変更を反映する。録画停止や接続失敗時の再試行間隔は5〜60秒。状態は kubectl get cameras で確認できる。

## 検証用の起動構成

1. このディレクトリで docker build -t petcam-rec:dev . を実行し、対象ノードでイメージを利用可能にする。
2. kubectl apply -f config/cameras.yaml でCRDを登録する。APIグループは petcam.murasame29.io を仮採用した。
3. 専用の名前空間に書き込み可能なPVC rec-staging、Secret rec-nats（キー url にNATS接続先）、Secret camera-cage（キー username、password）を用意する。JetStreamには cctv.recording.segment.ready.v1 を保存する永続ストリームを用意する。
4. 同じ名前空間に examples/rec.yaml を適用する。examples/camera.yaml のアドレスを実機に合わせて適用する。カメラを追加する場合はRoleのresourceNamesに許可するSecret名を追加する。

Cameraを編集できる利用者は接続先を指定できる。編集権限はカメラ管理者に限定する。認証情報を含むURLはFFmpegのプロセス引数に渡るため、Podのプロセス閲覧権限も限定する。

## 出力

PVC内の Camera UID/session-*/index.m3u8 と連番のTSファイルに映像のみを保存する。セグメントの目標は10秒で、実際の境界はキーフレームに依存する。完了したTSを検出し、相対パスをidおよびstorage_keyとしてcamera_uid、completed_at（UTCのファイル更新日時）、size（バイト）とともにJSONで発行する。受信側はidで冪等に処理する。JetStreamの保存確認後に .sent を作成し、未確認分は再走査で再送する。

現段階では全セッションを走査し、録画ファイルと送信済みマーカーを保持する。自動削除・二重録画・欠損補完・DB索引・視聴APIは後続工程。容量を監視できる短時間の検証環境で使用する。

## テスト

Linux、Go 1.26.2以上、FFmpeg（libx264）、ffprobe、Dockerを使用する。統合テスト用に専用のローカルサーバーを起動する。

```bash
go test ./...
go vet ./...
go install sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.23
export KUBEBUILDER_ASSETS="$(setup-envtest use -p path 1.35.x)"
docker run -d --rm --name petcam-test-rtsp -e MTX_RTSPTRANSPORTS=tcp -p 127.0.0.1:18555:8554 bluenviron/mediamtx:1
docker run -d --rm --name petcam-test-nats -p 127.0.0.1:14223:4222 nats:2-alpine -js
PETCAM_INTEGRATION=1 go test -count=1 -v ./...
docker stop petcam-test-rtsp petcam-test-nats
```

統合テストはenvtestのAPIサーバーにCameraを登録し、合成映像のHLS出力、Camera削除による停止、JetStream保存先の復旧後の再送を検証する。

### 実機での確認

上記のenvtestとローカルJetStreamを使用し、PETCAM_RTSP_URL（認証情報を含まないRTSP URL）、PETCAM_USERNAME、PETCAM_PASSWORDを環境変数として設定して統合テストを実行する。実機モードはMediaMTXの代わりに指定カメラから取得し、テスト用Kubernetes Secretを介して接続する。検証後は環境変数を解除する。録画先にはテスト用の一時ディレクトリを使う。

実機では先頭キーフレームの時刻が欠けることがある。FFmpegのsettsで先頭のPTSが欠けた場合に限りPTS/DTSを原点の1フレーム前に置く。録画後はパケットごとの時刻とDTSの単調増加を検査し、90 kHzの時刻精度でデコードを確認する。

### 録画区間の時刻

イベントの start_at と end_at は、HLSの PROGRAM-DATE-TIME と EXTINF から得たUTCの半開区間 [start_at, end_at) を表す。基準は録画ホストの時計で、completed_at はファイルの最終更新時刻。プレイリスト更新待ちのため、対応する区間が見つからない場合は最大15秒を目安に発行を保留する。異常終了などで時刻が取得できない場合は区間を省略して発行し、後続での照合対象とする。

## PostgreSQL録画索引

録画プロセスと別に、同じバイナリを rec index で起動する。DATABASE_URL にPostgreSQL接続先、NATS_URL に録画イベントの保存先を指定する。起動時に recording_segments テーブルとカメラ別時刻索引を作成するため、初回は対象スキーマへの作成権限が必要。JetStream側は録画プロセスと同一ストリームを使用する。

rec-index-v1 は録画イベントを受け取り、storage_key を一意キーにして書き込み、成功後にACKする。DB書き込みに失敗した場合は再配信を要求する。区間不明のファイルは時刻をNULLで記録する。現在の索引は統合前の一時録画を対象とする。

カメラUID、検索開始、検索終了を順に指定し、検索区間と重なる録画を取得する。

```sql
SELECT storage_key, start_at, end_at
FROM recording_segments
WHERE camera_uid = $1 AND end_at > $2 AND start_at < $3
ORDER BY start_at, storage_key;
```

統合テストでは PETCAM_TEST_DATABASE_URL にローカルのテスト専用PostgreSQLを指定すると、JetStreamからの索引作成と日時検索も検証する。
