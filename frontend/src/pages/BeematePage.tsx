/**
 * BeeMate 화면 — 받기 상태·설정, 보내기, 받은 항목, 기기 관리 (spec/beemate.md 「PC 수신 화면」).
 *
 * 받기 자체는 이 화면이 아니라 앱 전역의 BeemateReceiverProvider 가 한다 — 로그인한 탭이 있으면
 * 어느 화면에 있든 받는다. 여기서는 그 상태를 보여 주고 저장 폴더·알림을 바꾼다.
 */

import { useState } from "react";

import { type BeemateDevice, deleteDevice, updateDevice } from "@/api/beemate";
import { extractErrorMessage } from "@/api/client";
import { BeemateSender } from "@/components/BeemateSender";
import { DOWNLOADS, useBeemateReceiver } from "@/components/BeemateReceiver";
import { FavoriteStar } from "@/components/FavoriteStar";
import { PageHeader } from "@/components/PageHeader";
import { withBase } from "@/lib/basePath";
import { useToast } from "@/components/Toast";
import { InboxIcon } from "@/components/icons";
import { defaultDeviceName } from "@/lib/beemateReceive";
import { formatBytes, formatDateTime } from "@/lib/format";

const PLATFORM_LABEL: Record<string, string> = { android: "안드로이드", ios: "iPhone", web: "PC" };

export function BeematePage() {
  const toast = useToast();
  const {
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
    askNotification: onAskNotification,
    finishClipboard,
  } = useBeemateReceiver();
  const [editing, setEditing] = useState<{ id: number; name: string } | null>(null);

  // --- 동작 -----------------------------------------------------------------------

  const patchDevice = async (d: BeemateDevice, patch: Parameters<typeof updateDevice>[1]) => {
    // 낙관적 반영 — 실패하면 서버 목록으로 되돌린다.
    setDevices((list) => list.map((x) => (x.id === d.id ? { ...x, ...patch } : x)));
    try {
      await updateDevice(d.id, patch);
    } catch (err) {
      toast.error(extractErrorMessage(err, "기기 설정을 바꾸지 못했습니다."));
    }
    await refreshDevices();
  };

  const submitRename = async () => {
    if (!editing) return;
    const d = devices.find((x) => x.id === editing.id);
    const name = editing.name.trim();
    setEditing(null);
    if (d && name && name !== d.name) await patchDevice(d, { name });
  };

  const onDelete = async (d: BeemateDevice) => {
    const self = d.id === deviceId;
    const msg = self
      ? "이 브라우저를 기기 목록에서 지울까요? 드라이브를 다시 열면 새 기기로 등록됩니다."
      : `"${d.name}" 을(를) 지울까요? 그 기기로 가던 받지 않은 파일도 함께 지워집니다.`;
    if (!window.confirm(msg)) return;
    try {
      await deleteDevice(d.id);
      await refreshDevices();
    } catch (err) {
      toast.error(extractErrorMessage(err, "기기를 지우지 못했습니다."));
    }
  };

  // --- 화면 -----------------------------------------------------------------------

  const me = devices.find((d) => d.id === deviceId) ?? null;
  const statusText =
    receiver === "active"
      ? "받을 준비 완료"
      : receiver === "connecting"
        ? "연결 중…"
        : receiver === "other-tab"
          ? "이 브라우저의 다른 탭에서 받고 있습니다"
          : receiver.error;

  return (
    <div className="flex h-full flex-col">
      <div className="border-b border-token px-4 py-3 md:px-6 md:py-4">
        <PageHeader align="start">
          <h1 className="flex items-center gap-2 text-lg font-semibold">
            <span className="text-accent">
              <InboxIcon width={18} height={18} />
            </span>
            BeeMate
          </h1>
          <p className="mt-0.5 text-sm text-muted">
            내 기기끼리 주고받습니다. 받은 사진은 클립보드로, 파일은 폴더로. 드라이브에 로그인한 탭이 열려 있으면 어느 화면에 있든 다른 기기의 보낼 곳에 보이고 받습니다.
          </p>
          <p className="mt-0.5 text-sm text-muted">
            폰 앱:{" "}
            <a className="text-accent underline" href={withBase("/downloads/beemate.apk")} download>
              Android 앱 받기
            </a>{" "}
            (폰 브라우저로 이 페이지를 열어 받으세요)
          </p>
        </PageHeader>
      </div>

      <div className="flex-1 overflow-y-auto px-4 py-4 md:px-6">
        <div className="mx-auto max-w-3xl space-y-4">
          <section className="card grid gap-4 p-4 md:grid-cols-3">
            <div>
              <div className="label">이 브라우저</div>
              <div className="mt-1 flex items-center gap-2 font-medium">
                <span
                  className={`inline-block h-2 w-2 shrink-0 rounded-full ${receiver === "active" ? "bg-[color:var(--success)]" : "bg-muted-token"}`}
                />
                <span className="truncate">{me?.name ?? defaultDeviceName()}</span>
              </div>
              <div
                className={`mt-0.5 text-xs ${typeof receiver === "object" ? "text-danger" : "text-muted"}`}
              >
                {statusText}
              </div>
            </div>

            <div>
              <div className="label">저장 위치</div>
              <div className="mt-1 text-sm">
                {folder.kind === "ready" ? (
                  <span className="flex flex-wrap items-center gap-2">
                    <span className="font-medium">{folder.name}</span>
                    <button className="btn btn-ghost" onClick={() => void onPickFolder()}>
                      바꾸기
                    </button>
                    <button className="btn btn-ghost" onClick={() => void onForgetFolder()}>
                      해제
                    </button>
                  </span>
                ) : (
                  <>
                    <div className="font-medium">{DOWNLOADS}</div>
                    {folder.kind === "none" && (
                      <button
                        className="btn btn-ghost mt-1 px-0"
                        onClick={() => void onPickFolder()}
                      >
                        전용 폴더 지정
                      </button>
                    )}
                    {folder.kind === "needs-permission" && (
                      <button className="btn btn-secondary mt-1" onClick={() => void onRegrant()}>
                        “{folder.name}” 다시 허용
                      </button>
                    )}
                  </>
                )}
              </div>
            </div>

            <div>
              <div className="label">알림</div>
              <div className="mt-1 text-sm">
                {notifPerm === "granted" && <span>켜짐</span>}
                {notifPerm === "default" && (
                  <button className="btn btn-secondary" onClick={() => void onAskNotification()}>
                    알림 켜기
                  </button>
                )}
                {notifPerm === "denied" && (
                  <span className="text-muted">차단됨 — 브라우저 사이트 설정에서 허용하세요</span>
                )}
                {notifPerm === "unsupported" && <span className="text-muted">지원 안 함</span>}
              </div>
              {notifPerm === "default" && (
                <div className="mt-0.5 text-xs text-muted">탭이 뒤에 있을 때 사진 도착을 알려요</div>
              )}
            </div>
          </section>

          <BeemateSender devices={devices} selfId={deviceId} />

          <section className="card p-0">
            <h2 className="border-b border-token px-4 py-2 text-sm font-semibold">받은 항목</h2>
            {log.length === 0 ? (
              <p className="px-4 py-6 text-center text-sm text-muted">
                아직 받은 것이 없습니다. 다른 기기에서 이 브라우저로 보내면 여기에 나타납니다.
              </p>
            ) : (
              <ul className="divide-token">
                {log.map((it) => (
                  <li key={it.id} className="flex items-center gap-3 px-4 py-2 text-sm">
                    <div className="min-w-0 flex-1">
                      <div className="truncate font-medium">{it.name}</div>
                      <div
                        className={`text-xs ${it.status === "error" ? "text-danger" : it.status === "waiting-focus" ? "text-warning" : "text-muted"}`}
                      >
                        {formatBytes(it.size)} · {it.note}
                      </div>
                    </div>
                    {it.status === "waiting-focus" && (
                      <button className="btn btn-primary" onClick={() => void finishClipboard()}>
                        지금 복사
                      </button>
                    )}
                    <span className="shrink-0 text-xs text-muted">{formatDateTime(it.at)}</span>
                  </li>
                ))}
              </ul>
            )}
          </section>

          <section className="card p-0">
            <div className="border-b border-token px-4 py-2">
              <h2 className="text-sm font-semibold">기기 관리</h2>
              <p className="text-xs text-muted">
                보낼 곳 목록에는 ★ 기기(꺼져 있어도)와 지금 접속 중인 기기만 나옵니다. ★ 가 아닌
                기기는 30일 동안 접속이 없으면 자동으로 지워집니다.
              </p>
            </div>
            <ul className="divide-token">
              {devices.map((d) => (
                <li key={d.id} className="group flex items-center gap-3 px-4 py-2 text-sm">
                  <FavoriteStar
                    active={d.is_favorite}
                    onToggle={() => void patchDevice(d, { is_favorite: !d.is_favorite })}
                  />
                  <span
                    title={d.online ? "접속 중" : "꺼짐"}
                    className={`inline-block h-2 w-2 shrink-0 rounded-full ${d.online ? "bg-[color:var(--success)]" : "bg-muted-token"}`}
                  />
                  <div className={`min-w-0 flex-1 ${d.is_hidden ? "opacity-50" : ""}`}>
                    {editing?.id === d.id ? (
                      <input
                        className="input h-8 w-full"
                        autoFocus
                        maxLength={100}
                        value={editing.name}
                        onChange={(e) => setEditing({ id: d.id, name: e.target.value })}
                        onBlur={() => void submitRename()}
                        onKeyDown={(e) => {
                          if (e.key === "Enter") void submitRename();
                          if (e.key === "Escape") setEditing(null);
                        }}
                      />
                    ) : (
                      <button
                        className="block max-w-full truncate text-left font-medium hover:underline"
                        title="눌러서 이름 바꾸기"
                        onClick={() => setEditing({ id: d.id, name: d.name })}
                      >
                        {d.name}
                        {d.id === deviceId && (
                          <span className="ml-2 text-xs text-accent">이 브라우저</span>
                        )}
                      </button>
                    )}
                    <div className="text-xs text-muted">
                      {PLATFORM_LABEL[d.platform] ?? d.platform}
                      {d.last_seen_at && ` · 마지막 접속 ${formatDateTime(d.last_seen_at)}`}
                    </div>
                  </div>
                  <label className="flex shrink-0 cursor-pointer items-center gap-1.5 text-xs text-muted">
                    <input
                      type="checkbox"
                      checked={!d.is_hidden}
                      onChange={() => void patchDevice(d, { is_hidden: !d.is_hidden })}
                    />
                    보낼 곳에 표시
                  </label>
                  <button className="btn btn-ghost text-danger" onClick={() => void onDelete(d)}>
                    삭제
                  </button>
                </li>
              ))}
            </ul>
          </section>
        </div>
      </div>
    </div>
  );
}
