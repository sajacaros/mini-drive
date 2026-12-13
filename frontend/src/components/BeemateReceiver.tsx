/**
 * BeeMate 받기 — 앱 전역(로그인 중이면 어느 화면이든). spec/beemate.md 「PC 수신 화면」.
 *
 * 예전에는 /beemate 탭을 열어 둔 동안만 받았다. 이제는 드라이브에 로그인한 탭이 하나라도 있으면
 * 이 브라우저가 "접속 중" 기기가 되어 받는다. /beemate 화면은 같은 상태를 읽어 보여 주고 설정만 바꾼다.
 *
 * 설정 단계가 없다. 로그인하면 이 브라우저가 기기로 자동 등록되고(client_id), 바로 받는다.
 *  - 사진이든 파일이든 → 고른 폴더, 안 골랐으면 브라우저 다운로드 폴더(기본값). 클립보드 복사는 하지 않는다.
 * 처리가 끝나면 서버에 받음 확인을 보낸다.
 *
 * 스트림에는 내용이 오지 않는다. `hello`(내 기기 id)를 받으면 한 번, `pending` 신호마다 한 번
 * 목록을 당겨 간다(pull). 꺼져 있던 동안 온 것도 같은 경로로 받는다. 같은 전송이 두 번 당겨질
 * 수 있어 id 로 거르고, 처리는 한 줄로 세운다(폴더의 같은 이름 비켜 가기가 서로를 보도록).
 *
 * 같은 브라우저에서 탭을 여러 개 열면 같은 기기라 사진이 두 번 복사된다 — Web Locks 로 한
 * 탭만 받고, 그 탭을 닫으면 남은 탭이 이어받는다.
 */

import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useLocation } from "react-router-dom";

import {
  ackTransfer,
  type BeemateDevice,
  type BeemateSignal,
  type BeemateTransfer,
  fetchContent,
  listDevices,
  listPending,
} from "@/api/beemate";
import { extractErrorMessage } from "@/api/client";
import { showToast } from "@/components/Toast";
import {
  defaultDeviceName,
  type DirHandle,
  type FolderState,
  forgetFolder,
  getClientId,
  loadFolder,
  pickFolder,
  regrantFolder,
  saveAsDownload,
  saveToFolder,
} from "@/lib/beemateReceive";
import { subscribeSse } from "@/lib/sse";
import { useAuthStore } from "@/store/auth";

export type LogStatus = "receiving" | "done" | "error";

export interface LogItem {
  id: number;
  name: string;
  size: number;
  status: LogStatus;
  note: string;
  at: string;
}

/** 이 탭의 수신 상태. other-tab = 같은 브라우저의 다른 탭이 받는 중. */
export type ReceiverState = "connecting" | "active" | "other-tab" | { error: string };

// 기기 목록은 스트림의 devices 신호로 실시간 갱신한다. 이 주기는 신호를 놓쳤을 때를 위한 안전망.
const DEVICES_REFRESH_MS = 30_000;
const LOG_LIMIT = 50;
export const DOWNLOADS = "다운로드 폴더";
const BEEMATE_PATH = "/beemate";

function notify(title: string, body: string): void {
  if (typeof Notification === "undefined" || Notification.permission !== "granted") return;
  try {
    const n = new Notification(title, { body, tag: "beemate" });
    n.onclick = () => {
      window.focus();
      n.close();
    };
  } catch {
    /* 일부 환경(서비스 워커 필수)에서는 생성자가 막혀 있다 — 알림은 부가 기능 */
  }
}

/** 같은 브라우저의 탭 중 하나만 run 을 돌린다. 반환 함수로 내려놓는다(대기 중이면 대기 취소). */
function holdReceiverLock(name: string, run: () => () => void, onWaiting: () => void): () => void {
  const locks = (navigator as Navigator & { locks?: LockManager }).locks;
  if (!locks) return run(); // 미지원 브라우저 — 탭마다 받는다(중복 가능, 드묾)
  const abort = new AbortController();
  let release: (() => void) | null = null;
  let cleanup: (() => void) | null = null;
  void locks
    .request(name, { ifAvailable: true }, async (lock) => {
      if (lock) return hold();
      onWaiting();
      // 다른 탭이 쥐고 있다 — 그 탭이 닫힐 때까지 줄을 선다.
      return locks.request(name, { signal: abort.signal }, hold);
    })
    .catch(() => undefined); // abort 로 대기 취소
  function hold(): Promise<void> {
    cleanup = run();
    return new Promise<void>((resolve) => {
      release = resolve;
    });
  }
  return () => {
    abort.abort();
    cleanup?.();
    release?.();
  };
}

interface BeemateReceiverValue {
  deviceId: number | null;
  receiver: ReceiverState;
  devices: BeemateDevice[];
  /** 기기 관리의 낙관적 반영용 — 서버 반영 뒤 refreshDevices 로 맞춘다. */
  setDevices: (update: (list: BeemateDevice[]) => BeemateDevice[]) => void;
  refreshDevices: () => Promise<void>;
  log: LogItem[];
  folder: FolderState;
  pickFolder: () => Promise<void>;
  regrantFolder: () => Promise<void>;
  forgetFolder: () => Promise<void>;
  notifPerm: NotificationPermission | "unsupported";
  askNotification: () => Promise<void>;
}

const Ctx = createContext<BeemateReceiverValue | null>(null);

export function useBeemateReceiver(): BeemateReceiverValue {
  const v = useContext(Ctx);
  if (!v) throw new Error("BeemateReceiverProvider 밖에서 useBeemateReceiver 를 불렀습니다.");
  return v;
}

/**
 * 로그인한 동안 받는다. 로그아웃(user 없음)이면 아무것도 하지 않는다. 계정이 바뀌면 key 로 통째로
 * 새로 만든다 — 다음 계정이 앞 계정의 받은 항목·기기 목록을 보지 않게.
 */
export function BeemateReceiverProvider({ children }: { children: ReactNode }) {
  const userId = useAuthStore((s) => s.user?.id ?? 0);
  return (
    <ReceiverInner key={userId} userId={userId}>
      {children}
    </ReceiverInner>
  );
}

function ReceiverInner({ userId, children }: { userId: number; children: ReactNode }) {
  const location = useLocation();
  // 받는 쪽 알림을 BeeMate 화면 밖에서만 토스트로 — 화면에서는 받은 항목 목록이 그 역할을 한다.
  const onBeematePage = useRef(false);
  useEffect(() => {
    onBeematePage.current = location.pathname === BEEMATE_PATH;
  }, [location.pathname]);

  const [deviceId, setDeviceId] = useState<number | null>(null);
  const [receiver, setReceiver] = useState<ReceiverState>("connecting");
  const [devices, setDevices] = useState<BeemateDevice[]>([]);

  const [folder, setFolder] = useState<FolderState>({ kind: "none" });
  const folderRef = useRef<DirHandle | null>(null);
  const [notifPerm, setNotifPerm] = useState<NotificationPermission | "unsupported">(() =>
    typeof Notification === "undefined" ? "unsupported" : Notification.permission,
  );

  const [log, setLog] = useState<LogItem[]>([]);
  const seen = useRef(new Set<number>());
  const queue = useRef<Promise<void>>(Promise.resolve());

  const patchLog = useCallback((id: number, patch: Partial<LogItem>) => {
    setLog((items) => items.map((it) => (it.id === id ? { ...it, ...patch } : it)));
  }, []);

  const elsewhere = useCallback((message: string) => {
    if (!onBeematePage.current) showToast("info", message);
  }, []);

  // --- 기기 목록 ----------------------------------------------------------------

  const refreshDevices = useCallback(async () => {
    try {
      setDevices(await listDevices(true));
    } catch {
      /* 다음 주기에 다시 — 받기는 목록과 무관하게 계속된다 */
    }
  }, []);

  useEffect(() => {
    if (!userId) return;
    void refreshDevices();
    const t = setInterval(() => void refreshDevices(), DEVICES_REFRESH_MS);
    return () => clearInterval(t);
  }, [userId, refreshDevices]);

  useEffect(() => {
    void loadFolder().then(({ handle, state }) => {
      folderRef.current = handle;
      setFolder(state);
    });
  }, []);

  // --- 받기 -----------------------------------------------------------------------

  const receive = useCallback(
    async (t: BeemateTransfer) => {
      setLog((items) =>
        [
          {
            id: t.id,
            name: t.name,
            size: t.size,
            status: "receiving" as const,
            note: "받는 중",
            at: new Date().toISOString(),
          },
          ...items,
        ].slice(0, LOG_LIMIT),
      );
      try {
        const blob = await fetchContent(t.id);
        // 사진도 다른 파일처럼 저장만 한다(고른 폴더, 없으면 다운로드 폴더) — 클립보드 복사는 뺐다
        // (2026-12-13 사용자 결정). 저장했으니 서버에는 바로 받음 확인.
        const dir = folderRef.current;
        let where: string;
        if (dir && (await dir.queryPermission({ mode: "readwrite" })) === "granted") {
          where = `${await saveToFolder(dir, t.name, blob)} 저장`;
        } else {
          saveAsDownload(t.name, blob);
          where = DOWNLOADS;
        }
        await ackTransfer(t.id);
        patchLog(t.id, { status: "done", note: `저장됨 · ${where}` });
        elsewhere(`BeeMate — "${t.name}" 받음 · ${where}`);
        if (!document.hasFocus()) notify("파일이 도착했습니다", t.name);
      } catch (err) {
        seen.current.delete(t.id); // 다음 신호·재접속 때 다시 시도한다
        patchLog(t.id, { status: "error", note: extractErrorMessage(err, "받지 못했습니다") });
        if (!onBeematePage.current) showToast("error", `BeeMate — "${t.name}" 받지 못했습니다`);
      }
    },
    [patchLog, elsewhere],
  );

  const pull = useCallback(
    async (id: number) => {
      let items: BeemateTransfer[];
      try {
        items = await listPending(id);
      } catch {
        return; // 다음 신호나 재접속 때 다시 당긴다
      }
      for (const t of items) {
        if (seen.current.has(t.id)) continue;
        seen.current.add(t.id);
        queue.current = queue.current.then(() => receive(t));
      }
    },
    [receive],
  );

  useEffect(() => {
    if (!userId) return;
    const clientId = getClientId();
    const qs = new URLSearchParams({
      client_id: clientId,
      name: defaultDeviceName(),
      platform: "web",
    });
    let myId: number | null = null;
    return holdReceiverLock(
      `beemate-receiver-${userId}`,
      () => {
        setReceiver("connecting");
        return subscribeSse<BeemateSignal>(`/api/beemate/events?${qs}`, {
          onEvent: (signal) => {
            if (signal.type === "hello") {
              myId = signal.device_id;
              setDeviceId(signal.device_id);
              setReceiver("active");
              void refreshDevices(); // 접속 직후 온라인 표시를 바로 반영
              void pull(signal.device_id);
            } else if (signal.type === "pending" && myId != null) {
              void pull(myId);
            } else if (signal.type === "devices") {
              void refreshDevices(); // 다른 기기 접속·끊김·이름 바꾸기 — 서버가 바로 알려 준다
            }
          },
          onFatal: (_status, detail) => {
            setReceiver({ error: detail || "이 기기로 받을 수 없습니다." });
          },
        });
      },
      () => setReceiver("other-tab"),
    );
  }, [userId, pull, refreshDevices]);

  // --- 설정 -----------------------------------------------------------------------

  const onPickFolder = useCallback(async () => {
    try {
      const handle = await pickFolder();
      folderRef.current = handle;
      setFolder({ kind: "ready", name: handle.name });
    } catch (err) {
      if ((err as DOMException)?.name !== "AbortError") {
        showToast("error", extractErrorMessage(err, "폴더를 고르지 못했습니다."));
      }
    }
  }, []);

  const onRegrant = useCallback(async () => {
    const handle = folderRef.current;
    if (!handle) return;
    if (await regrantFolder(handle)) setFolder({ kind: "ready", name: handle.name });
  }, []);

  const onForgetFolder = useCallback(async () => {
    await forgetFolder();
    folderRef.current = null;
    setFolder({ kind: "none" });
  }, []);

  const askNotification = useCallback(async () => {
    if (typeof Notification === "undefined") return;
    setNotifPerm(await Notification.requestPermission());
  }, []);

  const value = useMemo<BeemateReceiverValue>(
    () => ({
      deviceId,
      receiver,
      devices,
      setDevices,
      refreshDevices,
      log,
      folder,
      pickFolder: onPickFolder,
      regrantFolder: onRegrant,
      forgetFolder: onForgetFolder,
      notifPerm,
      askNotification,
    }),
    [
      deviceId,
      receiver,
      devices,
      refreshDevices,
      log,
      folder,
      onPickFolder,
      onRegrant,
      onForgetFolder,
      notifPerm,
      askNotification,
    ],
  );

  return <Ctx.Provider value={value}>{children}</Ctx.Provider>;
}
