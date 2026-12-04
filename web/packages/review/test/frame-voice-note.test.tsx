// @vitest-environment jsdom
import { act, useSyncExternalStore } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it } from "vitest";
import type { BlurtHost, ReviewDoc } from "../src/host";
import { ReviewStore } from "../src/store";
import { StoreCtx } from "../src/ui/ctx";
import { Attachment, Slide } from "../src/ui/Stage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makeDoc(): ReviewDoc {
  return {
    schema: 3,
    scope: { project: "inbox" },
    source_video: null,
    _video: false,
    items: [
      {
        id: "YP-42",
        uid: "01JSHOTVOICETEST0000000001",
        kind: "issue",
        title: "设置页深色模式下保存按钮对比度过低",
        quote: "主音轨内容",
        time: { start: 0, end: 48 },
        frames: [
          {
            path: "/store/assets/u1/1.marked.png",
            t: 14,
            note: "这个保存按钮在深色模式下几乎看不清。",
            voice: "/store/assets/u1/voice-1.wav",
          },
          {
            path: "/store/assets/u1/2.marked.png",
            t: 31,
            text: "保存后未关闭",
            note: "点保存后弹窗还挂在页面上，得手动关闭。",
            voice: "/store/assets/u1/voice-2.wav",
          },
          {
            path: "/store/assets/u1/3.png",
            t: 42,
            caption: "手动关闭弹窗后的主列表",
          },
        ],
        clip: "/store/assets/u1/clip.mp4",
      },
    ],
  };
}

function makeHost(doc: ReviewDoc): BlurtHost {
  return {
    host: "macos",
    load: async () => ({ doc, etag: "e1" }),
    poll: async () => ({ etag: "e1" }),
    sendOps: async () => ({ ok: true, doc, etag: "e1" }),
    fileUrl: (p: string) => `yapper-app://file/${encodeURIComponent(p)}`,
  };
}

function Harness({ store, mode }: { store: ReviewStore; mode: "item" | "review" }) {
  useSyncExternalStore(store.subscribe, () => store.version);
  return <StoreCtx.Provider value={store}>{mode === "item" ? <Attachment /> : <Slide />}</StoreCtx.Provider>;
}

let root: Root | null = null;
let el: HTMLElement | null = null;
let store: ReviewStore | null = null;

afterEach(() => {
  act(() => root?.unmount());
  el?.remove();
  store?.dispose();
  root = el = store = null;
});

async function renderMode(mode: "item" | "review") {
  const doc = makeDoc();
  const s = (store = new ReviewStore(makeHost(doc), {
    mode,
    itemId: mode === "item" ? "01JSHOTVOICETEST0000000001" : undefined,
    lang: "zh-Hans",
  }));
  await s.load();
  el = document.body.appendChild(document.createElement("div"));
  root = createRoot(el);
  await act(async () => {
    root!.render(<Harness store={s} mode={mode} />);
  });
  return el;
}

describe("per-frame screenshot voice note UI", () => {
  it.each(["item", "review"] as const)(
    "shows thumbnail mic badges, per-frame voice note card, typed badge, and hides card on ordinary frames (%s mode)",
    async (mode) => {
      const container = await renderMode(mode);

      // Thumbnail strip shows mic badge on shots 1 and 2, NOT on shot 3 (ordinary frame)
      const thumbs = Array.from(container.querySelectorAll<HTMLButtonElement>(".strip .th:not(.vid)"));
      expect(thumbs).toHaveLength(3);
      expect(thumbs[0].querySelector(".th-mic")).not.toBeNull();
      expect(thumbs[1].querySelector(".th-mic")).not.toBeNull();
      expect(thumbs[2].querySelector(".th-mic")).toBeNull();

      // Frame 1 active: voice note card visible, no typed badge, compact audio player present
      const note1 = container.querySelector('[data-testid="frame-note"]');
      expect(note1).not.toBeNull();
      expect(note1!.querySelector('[data-testid="frame-note-typed"]')).toBeNull();
      expect(note1!.querySelector('[data-testid="frame-note-body"]')?.textContent).toBe(
        "这个保存按钮在深色模式下几乎看不清。",
      );
      expect(note1!.querySelector('[data-testid="frame-voice"] audio')?.getAttribute("src")).toContain("voice-1.wav");

      // Switch to Frame 2: shows BOTH typed tag and voice note + voice-2.wav
      await act(async () => {
        thumbs[1].click();
      });
      const note2 = container.querySelector('[data-testid="frame-note"]');
      expect(note2).not.toBeNull();
      expect(note2!.querySelector('[data-testid="frame-note-typed"]')?.textContent).toBe("文字：保存后未关闭");
      expect(note2!.querySelector('[data-testid="frame-note-body"]')?.textContent).toBe(
        "点保存后弹窗还挂在页面上，得手动关闭。",
      );
      expect(note2!.querySelector('[data-testid="frame-voice"] audio')?.getAttribute("src")).toContain("voice-2.wav");

      // Switch to Frame 3 (ordinary frame): frame-note card completely hidden, quiet caption shown
      await act(async () => {
        thumbs[2].click();
      });
      expect(container.querySelector('[data-testid="frame-note"]')).toBeNull();
      expect(container.textContent).toContain("手动关闭弹窗后的主列表");
    },
  );
});
