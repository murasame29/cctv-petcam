# ADR-0001 リポジトリとサービス構成

状態: 採用

## 決定

cctv-petcam をモノレポとして開発する。ドキュメントを docs/ に、サービスを services/ に配置する。

| パス | 責務 |
|---|---|
| services/web/ | Web UI、ライブ監視・録画再生・イベント閲覧 |
| services/api-server/ | API、認証・認可、録画・イベント検索、HLSおよびライブ接続の窓口 |
| services/rec/ | Kubernetesカメラ管理、録画Worker、録画統合、保存ライフサイクル |
| services/notifier/ | 将来のDiscord・Slack・汎用Webhook通知 |
| services/detector-server/ | AI推論API、推論Worker、検知イベント生成 |

各サービス配下に必要な実行単位や共有コードを配置する。rec 内の制御系・録画系・バッチ処理は独立にデプロイ・スケールできる構成を目指す。detector-server は録画と独立してGPUリソースを利用できるようにする。notifier は将来機能としてディレクトリのみ確保する。

## 理由

単一リポジトリでAPI契約、要件、実装を管理しながら、各サービスのビルドとKubernetes上の実行を独立させるため。
