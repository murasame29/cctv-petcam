import { useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import {
  PawPrint,
  Video,
  Play,
  History,
  Maximize,
  RefreshCw,
  Radio,
  ChevronRight,
  Clock3,
} from "lucide-react";
import { range, usePlayer, type Playback } from "./player";
import "./style.css";

type Clip = { from: number; to: number; session: string };
type Segment = { start: string; end: string; key: string };
const format = new Intl.DateTimeFormat("ja-JP", {
  timeZone: "Asia/Tokyo",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hourCycle: "h23",
});
const clock = (ms: number) => format.format(ms);
const date = (ms: number) =>
  new Date(ms + 9 * 3600000).toISOString().slice(0, 10);
const dayLength = 86400000;

function clips(data: Segment[]) {
  const groups: Clip[] = [];
  const tails = new Map<string, Clip>();
  for (const item of data) {
    const from = Date.parse(item.start),
      to = Date.parse(item.end);
    const session = item.key.split("/")[1];
    const last = tails.get(session);
    if (last && Math.abs(last.to - from) < 10 && from - last.from < 300000)
      last.to = to;
    else {
      const clip = { from, to, session };
      groups.push(clip);
      tails.set(session, clip);
    }
  }
  return groups.sort((a, b) => b.to - a.to);
}

function App() {
  const [now, setNow] = useState(Date.now);
  const [day, setDay] = useState(date(now));
  const [time, setTime] = useState(clock(now - 60000));
  const [items, setItems] = useState<Clip[]>([]);
  const [message, setMessage] = useState("");
  const [error, setError] = useState(false);
  const [loading, setLoading] = useState(true);
  const [playback, play] = useState<Playback | null>(null);
  const [elapsed, setElapsed] = useState(0);
  const { video, status, reconnect } = usePlayer(playback);
  const start = Date.parse(day + "T00:00:00+09:00");
  const latest = items[0]?.to;
  const recording = latest && now - latest < 35000;
  useEffect(() => {
    const tick = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(tick);
  }, []);
  useEffect(() => {
    const abort = new AbortController();
    setItems([]);
    setLoading(true);
    setMessage("");
    async function update() {
      try {
        const res = await fetch(
          "/api/recordings?" + range(start, start + dayLength),
          { signal: abort.signal },
        );
        if (!res.ok) throw Error();
        const list = clips(await res.json());
        if (!abort.signal.aborted) {
          setItems(list);
          setError(false);
        }
      } catch {
        if (!abort.signal.aborted) setError(true);
      } finally {
        if (!abort.signal.aborted) setLoading(false);
      }
    }
    update();
    const id = setInterval(update, 10000);
    return () => {
      abort.abort();
      clearInterval(id);
    };
  }, [start]);
  function select(item: Clip, at = item.from) {
    setMessage("");
    setElapsed(at - item.from);
    play({ ...item, offset: (at - item.from) / 1000 });
  }
  function seek() {
    const at = Date.parse(day + "T" + time + "+09:00");
    const options = items.filter((x) => x.from <= at && x.to > at);
    const item =
      options.find((x) => !x.session.startsWith("session-b-")) ?? options[0];
    if (item) select(item, at);
    else setMessage("指定した時刻に録画がありません");
  }
  const shown = playback ? playback.from + elapsed : now;
  return (
    <>
      <header>
        <div className="wrap">
          <strong>
            <i>
              <PawPrint size={21} />
            </i>
            Petcam
          </strong>
          <span className="clock">
            <Clock3 size={15} />
            {clock(now)} JST
          </span>
        </div>
      </header>
      <main className="wrap">
        <section>
          <div className="heading">
            <h1>ケージ 01</h1>
            <button
              className={playback ? "back" : "live"}
              onClick={() => (playback ? play(null) : reconnect())}
            >
              <Radio size={17} />
              {playback ? "ライブに戻る" : "ライブ"}
            </button>
          </div>
          <div className="player">
            <video
              ref={video}
              autoPlay
              muted
              playsInline
              controls={!!playback}
              onTimeUpdate={(e) =>
                setElapsed(e.currentTarget.currentTime * 1000)
              }
            />
            {status && (
              <div className="overlay">
                {status}
                {status !== "接続中…" && (
                  <button onClick={reconnect}>
                    <RefreshCw size={16} />
                    再接続
                  </button>
                )}
              </div>
            )}
            {!status && !playback && (
              <button
                className="expand"
                aria-label="全画面"
                onClick={() => video.current?.requestFullscreen()}
              >
                <Maximize size={19} />
              </button>
            )}
          </div>
          <div className="caption">
            <span>
              <Video size={17} />
              {playback ? "録画再生" : status ? "接続待ち" : "ライブ映像"}
            </span>
            <time>
              {date(shown).replaceAll("-", " / ")}　{clock(shown)}
            </time>
          </div>
          <div className="timeline">
            <div className="heading">
              <h2>録画タイムライン</h2>
              <small>{day.replaceAll("-", " / ")}</small>
            </div>
            <div className="track">
              {items.map((i) => (
                <button
                  key={i.session + i.from}
                  title={clock(i.from)}
                  aria-label={clock(i.from) + "から再生"}
                  onClick={() => select(i)}
                  style={{
                    left:
                      Math.max(0, ((i.from - start) / dayLength) * 100) + "%",
                    width: ((i.to - i.from) / dayLength) * 100 + "%",
                  }}
                />
              ))}
              {shown >= start && shown < start + dayLength && (
                <b
                  style={{ left: ((shown - start) / dayLength) * 100 + "%" }}
                />
              )}
            </div>
            <div className="ticks">
              {[0, 4, 8, 12, 16, 20, 24].map((h) => (
                <small key={h}>{String(h).padStart(2, "0")}:00</small>
              ))}
            </div>
          </div>
        </section>
        <aside>
          <h2>
            <History size={20} />
            録画を探す
          </h2>
          <form
            onSubmit={(e) => {
              e.preventDefault();
              seek();
            }}
          >
            <label>
              日付
              <input
                type="date"
                value={day}
                max={date(now)}
                onChange={(e) => {
                  if (e.target.value) setDay(e.target.value);
                }}
                required
              />
            </label>
            <label>
              時刻（JST）
              <input
                type="time"
                step="1"
                value={time}
                onChange={(e) => {
                  setTime(e.target.value);
                  setMessage("");
                }}
                required
              />
            </label>
            <button className="primary" disabled={loading || error}>
              <Play size={15} fill="currentColor" />
              指定時刻から再生
            </button>
            {message && <small role="status">{message}</small>}
          </form>
          <div className="heading">
            <h3>録画一覧</h3>
            {!loading &&
              !error &&
              day === date(now) &&
              (recording ? (
                <span className="rec">録画中</span>
              ) : (
                <small>録画更新待ち</small>
              ))}
          </div>
          <div className="list">
            {loading
              ? "読み込み中…"
              : error
                ? "録画一覧を取得できません"
                : !items.length
                  ? "この日の録画はありません"
                  : items.map((i) => (
                      <button
                        className={
                          playback?.from === i.from &&
                          playback.session === i.session
                            ? "selected"
                            : ""
                        }
                        key={i.session + i.from}
                        onClick={() => select(i)}
                      >
                        <Play size={14} />
                        {clock(i.from)} – {clock(i.to)}
                        <ChevronRight size={16} />
                      </button>
                    ))}
          </div>
        </aside>
      </main>
    </>
  );
}
createRoot(document.getElementById("root")!).render(<App />);
