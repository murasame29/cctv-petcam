# cctv-petcam

Linux amd64向け。1名前空間につき1リリースを使用する。録画と閲覧には同一PodのRWOボリュームを利用する。録画は1カメラにつき既定1系統、最大10台。APIは1台を指定して有効化できる。

## 導入

1. flowersではリポジトリ直下から deploy/flowers/install-nats.sh を実行する。専用namespace petcam、NetworkPolicy、トークンSecret、公式NATS Chart 2.15.4を用意する。単一NATSサーバーと2 GiBのLonghorn PVCを使う。既存トークンは再利用する。Helm管理の独立したリリースとして運用する。
2. 名前空間にPostgreSQLの接続先を格納したSecret petcam-db（キー url）を用意する。索引作成にはテーブル・索引・ビューの作成権限を要する。録画単体は index.enabled=false で動作する。
3. GitHub Actionsで発行済みのイメージタグを指定する。非公開パッケージの場合は imagePullSecrets を設定する。

```sh
helm upgrade --install cctv charts/cctv-petcam -n petcam \
  --set-string image.tag="sha-$GIT_SHA" \
  --set storage.storageClassName=longhorn-ssd \
  --set 'cameraSecrets[0]=camera-cage'
```

4. 許可した各カメラのSecret（username、password）を作成し、services/rec/examples/camera.yaml を実際の接続先に合わせて適用する。カメラ設定を変更できる利用者は管理者に限定する。CRDの更新は別途 kubectl apply -f charts/cctv-petcam/crds/ で反映する。
5. APIを利用する場合は api.enabled=true、api.cameraUID に Camera の metadata.uid、api.relayURL に /cage/whep を提供するMediaMTXのHTTPオリジンを設定する。Web UIを同梱する。現段階は kubectl -n petcam port-forward svc/cctv-petcam 18080:8080 でローカル閲覧する。WebRTCにはブラウザーから到達可能なICE経路も必要。

## 運用

- 録画PVCには残容量の下限 storage.reserveMiB（既定512）を設定する。下限以下で録画を止め、回復時に再開する。PVCはアンインストール後も保持する。再利用時は storage.existingClaim を指定する。
- Cameraの状態は kubectl -n petcam get cameras で確認する。StorageUnavailableは空き容量不足またはファイルシステムの状態取得失敗を示す。
- PostgreSQLの recording_gaps は重なりを考慮して10ミリ秒を超える録画間の空白を返す。先頭・末尾や区間不明の映像は判定対象外。
- JetStreamは ready と indexed の2ストリームを起動時に作成し、各7日保持する。DB登録後に indexed の保存確認を待って ready にACKする。再配信時は storage_key とイベントIDで重複を扱う。映像本体はPVCに保存する。
- flowersのNATSは名前空間内の app.kubernetes.io/name=cctv-petcam ラベルのPodからの4222/TCPに限定する。共有トークン認証を使い、クラスタ内通信は平文。カメラ・DB・NATSのSecretはChartに含めない。

## 開発とリリース

PRではGoテスト、合成カメラ統合試験、ChartとCRDの検証、amd64ビルドを実行する。mainへのpushでGHCRへ sha-<完全なSHA> タグのrecとAPIを発行する。v付きのSemVerタグで同一バージョンのイメージとOCI Chartを発行する。取得先は oci://ghcr.io/murasame29/charts/cctv-petcam 。

```sh
helm lint charts/cctv-petcam
helm template cctv charts/cctv-petcam --include-crds -n petcam
docker buildx build --platform linux/amd64 --load -t petcam-rec:k8s services/rec
docker buildx build --platform linux/amd64 --load -t petcam-api:k8s -f Dockerfile.api .
```

## 二重録画（オプトイン）

CRDを更新し、Helmの backup.enabled=true で別ノードの予備Workerを起動する。主系と別のReadWriteMany対応PVCを用意する。backup.existingClaim で既存PVCを指定できる。次に対象Cameraの spec.recording.replicas を2に設定する。予備Workerは専用のLeaseで動き、対象カメラだけに追加のRTSP接続を行う。kubectl get cameras で両系の状態と更新日時を確認する。

予備映像は session-b- で識別する。APIが予備PVCを読み取り専用でマウントし、主系で覆えない部分を含む録画を検索対象にする。両系の境界がずれた場合は再生区間に重複が生じうる。録画ファイルは両方のPVCに残るため、それぞれに全期間分の容量が必要。replicasを1に戻すと予備録画だけが停止する。予備PVCの閲覧にはbackup.enabledを維持する。

## 予備録画の重複整理

backup.compaction の既定は "off"。backup.enabled と index.enabled が有効な場合に "preview" で候補をログに出し、"apply" で対象の予備TSと送信マーカーを削除する。主系のマウントは常に読み取り専用。各モードは別のJetStreamコンシューマーで indexed イベントを処理する。初回起動時にはストリームの保持範囲内の過去イベントも対象になる。

録画終了から約1時間待ち、主系の録画が同一カメラの対象時間全体を覆い、かつ予備の全映像パケットのSHA-256列が主系に連続して含まれる場合だけ重複と判定する。FFprobeエラーやサイズ不一致では処理を保留する。主系の欠損、時刻不明、映像不一致の区間は保持する。主系の後着で再判定するには対象の indexed イベントを再配信する必要がある。重複率はカメラの配信内容やセグメント境界に依存する。

削除済みの行は pruned_at で識別し、欠損区間の計算から除外する。再生にはAPIが生成するプレイリストを使用する。FFmpegの作業用プレイリストには整理済みファイルの参照が残る。
