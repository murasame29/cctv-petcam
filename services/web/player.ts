import Hls from "hls.js";
import { useEffect, useRef, useState } from "react";

export type Playback = {
  session: string;
  from: number;
  to: number;
  offset: number;
};
export function usePlayer(playback: Playback | null) {
  const video = useRef<HTMLVideoElement>(null);
  const [status, setStatus] = useState("");
  const [attempt, retry] = useState(0);
  useEffect(() => {
    const el = video.current!;
    const abort = new AbortController();
    const { signal } = abort;
    let peer: RTCPeerConnection | undefined;
    let session: string | undefined;
    let hls: Hls | undefined;
    setStatus("接続中…");
    const fail = () => {
      if (!signal.aborted) setStatus("映像を取得できません");
    };
    const timer = setTimeout(fail, 16000);
    el.onplaying = () => {
      clearTimeout(timer);
      setStatus("");
    };
    el.onerror = fail;
    async function live() {
      const pc = new RTCPeerConnection();
      peer = pc;
      pc.addTransceiver("video", { direction: "recvonly" });
      pc.ontrack = (e) => {
        el.srcObject = new MediaStream([e.track]);
      };
      pc.onconnectionstatechange = () => {
        if (["disconnected", "failed"].includes(pc.connectionState)) fail();
      };
      await pc.setLocalDescription(await pc.createOffer());
      const response = await fetch("/cage/whep", {
        method: "POST",
        headers: { "Content-Type": "application/sdp" },
        body: pc.localDescription!.sdp,
        signal,
      });
      if (!response.ok) throw Error();
      session = response.headers.get("Location") ?? undefined;
      await pc.setRemoteDescription({
        type: "answer",
        sdp: await response.text(),
      });
    }
    if (!playback) live().catch(fail);
    else {
      const params = range(playback.from, playback.to);
      params.set("session", playback.session);
      const url = "/api/play.m3u8?" + params;
      if (Hls.isSupported()) {
        hls = new Hls({ startPosition: playback.offset });
        hls.on(Hls.Events.ERROR, (_, e) => {
          if (e.fatal) fail();
        });
        hls.loadSource(url);
        hls.attachMedia(el);
      } else {
        el.onloadedmetadata = () => {
          el.currentTime = playback.offset;
        };
        el.src = url;
      }
    }
    return () => {
      abort.abort();
      clearTimeout(timer);
      el.onplaying = el.onerror = el.onloadedmetadata = null;
      hls?.destroy();
      if (session?.startsWith("/cage/whep/"))
        void fetch(session, {
          method: "DELETE",
          signal: AbortSignal.timeout(2000),
        })
          .catch(() => {})
          .finally(() => peer?.close());
      else peer?.close();
      if (peer) {
        peer.ontrack = null;
        peer.onconnectionstatechange = null;
      }
      el.srcObject = null;
      el.removeAttribute("src");
      el.load();
    };
  }, [playback, attempt]);
  return { video, status, reconnect: () => retry((x) => x + 1) };
}
export function range(from: number, to: number) {
  return new URLSearchParams({
    from: new Date(from).toISOString(),
    to: new Date(to).toISOString(),
  });
}
