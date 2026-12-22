# 基本設計書 — IPカメラ監視基盤

文書状態: 初版設計案 / 2026-12-21

関連文書: [要件定義書](requirements.md)

## 1. アーキテクチャ

```mermaid
flowchart LR
  C[Camera CRD / Policy CRD] --> O[Camera Controller]
  L[Kubernetes Lease] <--> O
  O --> A[Recording Worker A]
  O --> B[Recording Worker B]
  CAM[IPカメラ / RTSP] --> A
  CAM --> B
  A --> P1[一時録画 PV A]
  B --> P2[一時録画 PV B]
  P1 --> M[録画統合]
  P2 --> M
  M --> S[確定録画 PV]
  M --> DB[(PostgreSQL)]
  A --> MEDIA[WebRTC 配信]
  B -. フェイルオーバー .-> MEDIA
  A --> AI[AI推論 Worker]
  B -. フェイルオーバー .-> AI
  AI --> BUS[NATS JetStream]
  A -. セグメント確定 .-> BUS
  B -. セグメント確定 .-> BUS
  BUS --> M
  BUS --> LC
  BUS --> E[イベント管理]
  E --> DB
  S --> LC[ライフサイクル Worker]
  LC --> S
  LC --> DB
  S --> API[Backend API / HLS]
  DB --> API
  MEDIA --> UI[Web UI]
  API --> UI
```

| コンポーネント | 責務・技術候補 |
|---|---|
| Camera Controller | Go/controller-runtime、宣言的設定の調停と録画割り当て。2レプリカ以上、LeaseによるLeader Election |
| Recording Worker | Goでカメラ別FFmpegプロセスの起動・監視・停止・再接続を管理。入力の共有と映像・フレーム供給 |
| Media Gateway | WebRTCシグナリングと配信、購読者の管理。既存ライブラリまたはメディアサーバーを選定 |
| Recording Merger | 一時セグメントの検証、欠損補完、確定録画への公開 |
| Lifecycle Worker | ポリシーに基づく圧縮・期限削除。録画とは独立した非同期処理 |
| AI Worker | C++による推論実装、軽量YOLO系モデル、ONNX Runtime等のC++ APIを候補とする。CPU/GPUを選択 |
| Event Service | 出現・領域イベントの状態管理、索引化。将来の通知連携点 |
| Backend API | Go、カメラ・録画・イベントの問い合わせ、HLSプレイリスト生成、認可 |
| Web UI | React/TypeScript、ライブ一覧・録画タイムライン・イベント一覧 |
| NATS JetStream | 非同期の処理依頼・完了イベント、永続化と再配信 |
| PostgreSQL | 録画・イベント・処理ジョブの永続メタデータ |
| Observability | Prometheus、OpenTelemetry、構造化ログ |

### 実装言語

- サーバーサイド・Controller・Worker管理・イベント処理・APIの基本実装はGoとする。
- AI推論の実行部分はC++とし、CPUおよびNVIDIA T4を利用するGPU実行に対応する。モデルの学習・変換・精度評価には必要に応じてPythonのツールを利用する。
- 性能改善は測定に基づき進め、映像処理や推論前後処理などネイティブ実装が有効な部分は将来的にC++で実装する。FFmpegによる映像処理は引き続き利用する。
- GoとC++は原則としてサービスまたはプロセスの境界で連携する。必要なデータ型、エラー、タイムアウト、バージョン互換性をインターフェースで定義する。プロセス内連携は測定結果に基づき検討する。
- Web UIはReact/TypeScriptを使用する。

サービス分割は論理的な責務とする。初期実装では統合・ライフサイクル・イベント管理を同一プロセスに配置することも可能。

## 2. カメラとWorkerの配置

### 初期対象カメラ DC-D4237RX-CON

IDIS DC-D4237RXの公開仕様をベースに採用する。-CON固有の資料は未確認であり、ファームウェア差やRTSP設定を実機で確認する。

| 項目 | 公開仕様（DC-D4237RX） | 採用方針 |
|---|---|---|
| 解像度・fps | 最大1920×1080 / 30fps (WDR) | Primaryを1080p/30fpsに設定 |
| 映像コーデック | H.264、H.265、M-JPEG | RTSPの既定をH.264とする。取扱説明書ではH.265がRTSP/ONVIF非対応とされている |
| 追加解像度 | 1280×720、640×360、352×240 | Secondaryは640×360を暫定採用、一覧用途。推論は小型生体の検知精度が不足する場合、Primaryからフレーム取得 |
| 配信 | 4ストリーム、RTSP、ONVIF Profile S/T (現行製品仕様) | RTSP/TCPを既定とし、ONVIF連携は将来検討 |
| 光学・撮影 | 2.8–12 mm 電動バリフォーカル、昼夜切替、IR、120dB WDR | ケージ全体を撮影。近距離のIR反射、樹脂・ガラス越しの白飛び、夜間の実効fpsを評価 |
| 給電・設置 | IEEE 802.3af Class 3またはDC12V、屋内向け | PoE接続を想定し、PoEスイッチの給電容量を実機に合わせて確認 |

参考資料: [日本語オペレーションマニュアル p.22](https://www32.jvckenwood.com/jvc/system/pro-dl/fls_dl/mn/DC-D4236x_OM_v1.3.pdf#page=22)、[IDIS製品仕様](https://idisglobal.com/index/product_view/3742?country=target&lang=EN)、[SELCO仕様書](https://selco.ne.jp/wordpress/wp-content/uploads/2024/04/DC-D4237RX-Spec-1.pdf)、[日本語設置マニュアル](https://www32.jvckenwood.com/jvc/system/pro-dl/fls_dl/mn/DC-D4236x_IM_v1.6.pdf#page=6)。

#### RTSP接続と設定

- [日本語オペレーションマニュアル p.14–15](https://www32.jvckenwood.com/jvc/system/pro-dl/fls_dl/mn/DC-D4236x_OM_v1.3.pdf#page=15) に従い、カメラ側でRTSPを有効化する。ポート554を暫定既定値とし、Primaryは /trackID=1、Secondaryは /trackID=2、Tertiaryは /trackID=3 を使用する。
- URLの認証情報はSecretから実行時に補い、記録・ログではマスクする。カメラ用ネットワークのRTSPポートは録画Workerから到達可能とし、閲覧者はWebRTC/HLSを経由する。
- 通常録画はPrimaryへの二つの独立したRTSPセッション。Secondaryは選択中の一系統から共有する。1台につき通常2〜3セッションを想定する。
- シリーズの設置説明書には同時リモート監視10人の記載があるが、RTSPのセッション上限や同時設定時の性能は保証値として扱わず、二重録画とSecondaryを実機で試験する。
- 常時録画のため動きに応じたフレーム間引き機能（MAT）は無効を基本とする。H.264のCBR/VBR、実際の平均/ピークビットレート、GOP、シャッター設定を計測し、容量と配信遅延を調整する。

### Worker配置

- 初期は1 Worker Podあたり最大10カメラを目安とし、上限は設定可能。10台のカメラを二重録画するには最低2 Worker Podが必要。
- Controller がWorkerの割り当て枠、健康状態、ノードを考慮し、カメラごとの録画レプリカを異なるノードへ配置する。KubernetesのPod anti-affinityやtopology spreadも利用する。
- Workerはカメラ別のFFmpegプロセスを管理し、負荷や接続異常を報告する。割り当ての世代番号により古い指示が有効にならないようにする。
- Leader交代時は現在のリソースとWorker状態から調停を再開する。録画処理はControllerの短時間停止中も継続する。
- カメラ障害は指数バックオフとジッターで再接続する。録画は二系統、ライブと推論は正常な一系統を選択し、障害時に切り替える。
- 分散規模はカメラ数だけでなく入力ビットレート、CPU、メモリー、PV帯域、推論負荷で制御する。Pod数は実測で調整し、段階的に負荷試験する。

## 3. Kubernetes API

カメラおよびポリシーは名前空間内リソースとし、参照先も同じ名前空間を初期方針とする。API Groupは仮名であり、リポジトリ名決定後に確定する。

```yaml
apiVersion: surveillance.example.io/v1alpha1
kind: Camera
metadata:
  name: gecko-cage
spec:
  source:
    url: rtsp://192.168.1.100:554/trackID=1
    subStreamURL: rtsp://192.168.1.100:554/trackID=2
    transport: tcp
    credentialsSecretRef:
      name: gecko-camera-credentials
  recording:
    policyRef: standard
    replicas: 2
  detection:
    policyRef: reptile
    enabled: true
    regions:
      - name: cage-exit
        polygon: [[0.70, 0.25], [0.95, 0.25], [0.95, 0.80], [0.70, 0.80]]
        events: [enter, exit]
```

```yaml
apiVersion: surveillance.example.io/v1alpha1
kind: RecordingPolicy
metadata:
  name: standard
spec:
  storageBackendRef: local-pv
  retention: 168h
  tiers:
    - after: 24h
      resolution: {width: 1280, height: 720}
      fps: 15
    - after: 72h
      resolution: {width: 854, height: 480}
      fps: 5
  preserveEventQuality: true
---
apiVersion: surveillance.example.io/v1alpha1
kind: DetectionPolicy
metadata:
  name: reptile
spec:
  modelRef: reptile-detector
  classes: [gecko, lizard]
  inferenceFPS: 5
  confidenceThreshold: 0.6
  event:
    preRoll: 5s
    postRoll: 5s
    lostTimeout: 3s
```

上記の品質・閾値・秒数は暫定既定値。実映像で調整する。モデル依存のクラス名はモデル設定で対応付ける。

Camera.status は observedGeneration、Connected、Recording、DetectionReady の各 Condition、正常録画レプリカ数、最新録画時刻、最終エラーを保持する。高頻度の映像情報はメトリクス/DBで扱う。StorageBackend はPVを参照し、S3互換実装は将来対応。認証情報の平文はSpec・ログ・メトリクスへ記録しない。

## 4. 録画と欠損補完

1. 各Workerはカメラから独立してRTSP入力を取得し、FFmpegで短いセグメント（暫定10秒、キーフレーム境界に依存）を生成する。
2. セグメント確定後にカメラUID、Worker/レプリカID、開始・終了UTC、PTS補正情報、コーデック、サイズ、検証結果を索引として記録する。未完のファイルは公開しない。
3. 統合処理は時間区間の重なりと実際のデコード可能性を検査し、優先側が正常なら採用し、欠損時は代替側を採用する。GOP差・時計差・境界ずれを許容し、必要な区間だけ再エンコードを検討する。
4. 確定ファイルの永続化と索引更新完了後に一時録画を削除する。処理中断時はID・世代・状態から再処理し、重複確定と誤削除を防ぐ。
5. 両系統の欠損は録画索引に欠損区間として記録する。カメラ本体、共通回線、共通ストレージ障害は二重録画でも復元できない場合がある。

タイムスタンプはUTCを基準にし、カメラの時計ずれを計測する。HLSプレイリストには必要に応じて不連続区間を反映し、再生時に欠損を明示する。

## 5. 映像配信

- ライブはWebRTC。カメラ入力を共有し、閲覧者ごとにRTSP接続を追加しない。対応コーデックのパススルーを優先し、ブラウザーと非互換の場合に変換する。
- 約1秒の目標に向け、入力バッファ、GOP、LAN環境のシグナリング及びICE接続を実機測定する。
- メイン・サブストリーム対応機種では、一覧に低解像度、個別閲覧に高解像度を使用できるようにする。
- 録画はHLS。APIがカメラUIDと指定時刻から確定セグメントを検索しプレイリストを生成する。タイムラインの時刻表示は利用者のタイムゾーンで行う。
- AIイベント再生は開始・終了と前後時間からHLS区間を生成する。イベント区間を参照方式で保持し、映像の重複保存を避ける。

## 6. ストレージとライフサイクル

| 経過時間 | 暫定品質 |
|---|---|
| 0〜24h | Hot: 1080p/30fps、入力を可能な限りそのまま保存 |
| 24〜72h | Warm: 720p/15fps |
| 72〜168h | Cold: 480p/5fps |
| 168h以降 | 保持期限切れとして削除 |

PVの録画配置はストレージクラスの障害領域とアクセスモードを考慮し、別ノードの一時録画から統合処理へ読み出せる構成が必要。確定録画は一コピーで管理し、ストレージ基盤自身の冗長性は別途確認する。

圧縮は非同期ジョブとし、セグメントを変換、再生検証、新版の索引への切り替え、旧版削除の順で処理する。イベント品質保持ポリシーが有効な区間は低品質化対象から除外する。保持期限はイベント品質保持時も適用する。容量逼迫時は期限切れ・一時領域整理を優先し、未期限の削除は設定した優先度に従い欠損として記録する。

StorageBackendのインターフェースは作成、読み出し、検証、削除、容量監視を定義し、初期はPV、将来はS3実装を追加する。

## 7. AI解析・イベント

C++のAI Workerは正常な入力一系統から低頻度のフレームを取得する。CPU/GPU切替、モデル情報、閾値、推論FPSをポリシー管理する。T4の利用はKubernetes上のGPUリソース割り当てを前提とする。推論待ちが増えた場合は古いフレームを間引き、録画処理にバックプレッシャーを伝播させない。

出現イベントは「未検知 → 検知中 → 消失猶予 → 終了」の状態で管理する。猶予中に再検知すれば同じイベントを延長する。複数の個体はカメラ単位の出現イベントへ集約し、領域判定用に必要に応じて追跡情報を利用する。

ROIは正規化座標（0〜1）の多角形。接近・進入・退出は対象の検知位置と領域境界の変化から判定する。短い検知抜けや境界での揺れは猶予時間・連続フレーム条件で抑制する。推論停止中は消失と区別して観測不能を記録する。

学習・評価には実ケージ映像を利用し、明暗・背景・個体差を含むデータを分けて評価する。専用モデルへのファインチューニングを想定し、精度の測定結果をもとにポリシーを調整する。

## 8. データモデルとAPI

| データ | 主要項目・索引 |
|---|---|
| recording_segments | ID、camera_uid、start_at、end_at、tier、storage_key、codec、状態、品質、世代。camera_uid/start_at の索引 |
| recording_gaps | camera_uid、start_at、end_at、理由、回復状態 |
| detection_events | ID、camera_uid、type、start_at、end_at、playback_start_at、playback_end_at、tags、confidence、thumbnail、model_version、状態 |
| region_events | event_id、region_id、enter/exit/approach、時刻 |
| processing_jobs | 種別、対象ID、世代、状態、試行回数、期限・ロック情報 |

高頻度の録画索引は時間単位に分割できることを検証し、期限削除を効率化する。永続メタデータをDBに集約し、DB停止中は各録画ファイルと耐久性のあるローカルメタデータを保持する。復旧後はスキャン・再登録で索引を再構築する。

APIの論理仕様（パスは暫定）:

- GET /api/v1/cameras — 許可されたカメラと接続状態
- POST /api/v1/cameras/{id}/live — WebRTC接続の開始
- GET /api/v1/cameras/{id}/timeline — 時間範囲、録画区間と欠損
- GET /api/v1/cameras/{id}/recordings/playlist — 日時範囲のHLS
- GET /api/v1/events — カメラ・日時・タグで検索
- GET /api/v1/events/{id} — イベント詳細・再生情報

すべての映像アクセスでカメラ単位に認可し、直接セグメントURLにも適用する。検索APIはページング、明示的なUTC時刻、エラー応答を備える。カメラの登録・変更はCRDを通じて実施する。

## 9. イベント駆動アーキテクチャ

同期処理はUI/APIの問い合わせ、WebRTCシグナリング、映像取得・配信など応答や連続データ転送が必要な経路に用いる。録画統合、圧縮・期限削除、AI検知結果の反映、将来の通知はNATS JetStreamを利用した非同期処理とする。

| Subject（暫定） | 発行元 | 消費側 |
|---|---|---|
| cctv.recording.segment.ready.v1 | rec Worker | 録画統合Worker |
| cctv.recording.segment.committed.v1 | 統合Worker | 録画索引・保持計画 |
| cctv.lifecycle.job.requested.v1 | 保持計画 | Lifecycle Worker |
| cctv.lifecycle.job.completed.v1 | Lifecycle Worker | 録画索引 |
| cctv.detection.event.updated.v1 | detector-server | イベント索引・将来のnotifier |

メッセージはID、種別、スキーマバージョン、UTC時刻、カメラUID、対象ID、世代、および必要な参照情報を含める。動画・高頻度の画像フレームは専用の映像経路またはストレージを利用し、イベントには参照とメタデータを格納する。

- JetStreamを利用し、処理ごとのdurable consumer、明示ACK、再試行・再配信で障害に対応する。受信側は同一イベントID・対象世代で冪等に永続状態を更新し、完了後ACKする。
- DBトランザクションで業務状態とoutboxを更新し、別の発行処理でJetStreamの保存確認後に送信済みとする。録画ファイルは完了メタデータと永続一時キューを保持し、DB/NATS復旧後に発行・再照合する。
- 順序に依存するカメラ単位のイベントには世代または連番を持たせ、欠落・逆順を検出し、再処理や状態再確認を行う。長時間失敗したイベントはエラー記録・手動再処理の対象にする。
- ライフサイクルの期限到来はスケジューラーが対象を検索して依頼イベントを発行する。複数Workerはキューを共有して別々の仕事を処理する。
- クラスター内にNATSをデプロイ可能とする。初期は検証用構成、運用時は永続PVと複数ノードに分散したJetStreamレプリカを検討する。Subject単位の権限、TLS、滞留量、再配信数、容量を監視する。
- 制御系のカメラ調停はKubernetes API/Leaseを利用する。イベント基盤停止中も録画・ライブを継続させ、永続キューを復旧後に処理する。容量上限と復旧可能時間はストレージ計画に含める。

参考: [NATS JetStream](https://docs.nats.io/concepts/jetstream)、[JetStream pull consumers](https://docs.nats.io/learn/jetstream/pull-consumers)。

## 10. 可用性と運用

| 障害 | 基本動作 |
|---|---|
| カメラ切断 | バックオフ付き再接続、状態・欠損を記録 |
| Worker停止 | 他方から補完、Controllerで再配置 |
| Controller停止 | Leaseで引き継ぎ、既存録画は継続 |
| GPU/AI停止 | 録画・ライブ継続、推論観測不能を記録 |
| DB停止 | 録画と耐久的な一時メタデータの保存を継続、復旧後に索引再構築 |
| NATS停止 | 録画・ライブ継続、復旧後に永続一時キュー・outboxを再発行 |
| PV/容量不足 | 接続可能な系統で録画継続、期限処理・容量制御・欠損記録 |
| ライフサイクル途中停止 | ジョブを再取得して冪等に再実行 |

制御系にはLease、ジョブにはDBの排他・処理世代を使用する。APIは複数レプリカへ負荷分散。Prometheusで接続カメラ数、録画欠損率、配信遅延、FFmpeg再起動回数、推論待ち・精度評価、PV利用率、ジョブ失敗を監視する。OpenTelemetryでAPI・ジョブの処理経路を追跡する。

## 11. UI

- ライブ一覧と個別視聴、接続・録画状態、映像品質。
- 録画タイムライン、日時選択、欠損区間表示、HLS再生。
- AIイベント一覧、サムネイル、タグ、時刻、領域、前後映像。
- カメラ・領域・モデル情報の参照。設定変更はCRDを使用する。

## 12. 実装計画

1. リポジトリ、Goプロジェクト、CRD、Controller、Worker、NATS JetStreamのイベント契約・障害復旧の骨格。
2. RTSP/FFmpegによる単一カメラ録画、PV保存・索引・HLS再生。
3. WebRTCライブ、カメラ単位の認可、Web UI。
4. 複数カメラの割り当て、二重録画と欠損補完、障害試験。
5. 保持・圧縮ジョブ、PV容量管理、整合性試験。
6. AIモデル評価、推論Worker、出現/領域イベント、イベント再生。
7. 10台の統合負荷・連続稼働試験、クラスター上での運用確認。
8. 精度と負荷実測に基づく改善。通知とS3互換保存は後続開発。

各段階は独立して動作確認し、初期リリース完了には要件定義書の受け入れ条件を満たすことを必要とする。設計の暫定値と未確定事項は検証時に更新する。
