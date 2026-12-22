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
docker run -d --rm --name petcam-test-rtsp -e MTX_RTSPTRANSPORTS=tcp -p 127.0.0.1:18554:8554 bluenviron/mediamtx:1
docker run -d --rm --name petcam-test-nats -p 127.0.0.1:14222:4222 nats:2-alpine -js
PETCAM_INTEGRATION=1 go test -count=1 -v ./...
docker stop petcam-test-rtsp petcam-test-nats
```

統合テストはenvtestのAPIサーバーにCameraを登録し、合成映像のHLS出力、Camera削除による停止、JetStream保存先の復旧後の再送を検証する。
