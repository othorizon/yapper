// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ReviewStore } from "../src/store";
import type { BlurtHost, OpenVideoRequest, ReviewDoc } from "../src/host";
import { createMacosHost } from "../src/hosts/macos";
import { StoreCtx } from "../src/ui/ctx";
import { Attachment, Stage } from "../src/ui/Stage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root | null = null;
let el: HTMLElement | null = null;
let mountedStore: ReviewStore | null = null;

afterEach(() => {
  act(() => root?.unmount());
  el?.remove();
  mountedStore?.dispose();
  root = el = mountedStore = null;
});

function makeHost(doc: ReviewDoc, presign?: (fid: string) => Promise<string | null>): BlurtHost {
  return {
    host: "macos",
    load: async () => ({ doc, etag: "e1" }),
    poll: async () => ({ etag: "e1" }),
    sendOps: async () => ({ ok: true, doc, etag: "e1" }),
    fileUrl: (p: string) => (/^https?:\/\//i.test(p) ? p : `yapper-app://file/${encodeURIComponent(p)}`),
    presignFile: presign,
  };
}

describe("layered recording media & privacy isolation", () => {
  it("separates item clip from owner-only original recording context", async () => {
    const doc: ReviewDoc = {
      schema: 3,
      scope: { project: "inbox" },
      source_video: null,
      _video: false,
      items: [
        {
          id: "IN-1",
          uid: "01J00000000000000000000001",
          kind: "issue",
          title: "Owner recording item",
          time: { start: 12, end: 30 },
          frames: [{ path: "/store/assets/u1/1.jpg", t: 15 }],
          clip: "/store/assets/u1/clip.mp4",
          cloud_permission: "owner",
          _session_context: {
            session_id: "20261204-100000",
            video: "/store/sessions/20261204-100000/recording.mp4",
            video_available: true,
            video_file_id: "uf_full_1",
            siblings: [
              { uid: "01J00000000000000000000001", id: "IN-1", title: "Owner recording item", state: "todo", time: { start: 12, end: 30 } },
              { uid: "01J00000000000000000000002", id: "IN-2", title: "Second item", state: "todo", time: { start: 40, end: 55 } },
            ],
          },
        },
      ],
    };

    const store = new ReviewStore(makeHost(doc), { mode: "item", itemId: "01J00000000000000000000001" });
    await store.load();
    const it = store.item!;
    const media = store.mediaItems(it);

    // Item-layer media strip contains only frames + clip (never orig)
    expect(media.map((m) => m.kind)).toEqual(["img", "clip"]);
    expect(store.isSharedViewer(it)).toBe(false);
    expect(store.hasVideo(it)).toBe(true);
    expect(store.sessionContext(it)?.siblings).toHaveLength(2);

    await store.openOrig(false);
    expect(store.origOpen).toBe(true);
    expect(store.origUrl).toContain("recording.mp4");
  });

  it("hides original recording completely for shared viewers (teammates)", async () => {
    const doc: ReviewDoc = {
      schema: 3,
      scope: { project: "inbox" },
      source_video: "/store/sessions/20261204-100000/recording.mp4",
      _video: true,
      items: [
        {
          id: "IN-2",
          uid: "01J00000000000000000000002",
          kind: "issue",
          title: "Shared item from teammate",
          time: { start: 40, end: 55 },
          clip: "/store/assets/u2/clip.mp4",
          cloud_permission: "read",
          _readonly: true,
          // Even if stale context were present, store must enforce non-owner hiding
          _session_context: {
            session_id: "20261204-100000",
            video: "/store/sessions/20261204-100000/recording.mp4",
            video_available: true,
            video_file_id: "uf_full_1",
            siblings: [],
          },
        },
      ],
    };

    const store = new ReviewStore(makeHost(doc), { mode: "item", itemId: "01J00000000000000000000002" });
    await store.load();
    const it = store.item!;

    expect(store.isSharedViewer(it)).toBe(true);
    expect(store.readOnly(it)).toBe(true);
    expect(store.sessionContext(it)).toBeNull();
    expect(store.hasVideo(it)).toBe(false);
    expect(store.mediaItems(it).map((m) => m.kind)).toEqual(["clip"]);
  });

  it("falls back to owner presigned cloud URL when local recording was cleaned up", async () => {
    const presign = vi.fn(async () => "https://oss.example.com/presigned/recording.mp4?sig=abc");
    const doc: ReviewDoc = {
      schema: 3,
      scope: { project: "inbox" },
      items: [
        {
          id: "IN-3",
          uid: "01J00000000000000000000003",
          kind: "issue",
          title: "Cleaned local video item",
          time: { start: 5, end: 18 },
          cloud_permission: "owner",
          _session_context: {
            session_id: "20261204-110000",
            video: null,
            video_available: false,
            video_file_id: "uf_archived_full",
            siblings: [],
          },
        },
      ],
    };

    const store = new ReviewStore(makeHost(doc, presign), { mode: "item", itemId: "01J00000000000000000000003" });
    await store.load();
    expect(store.hasVideo(store.item!)).toBe(true);

    await store.openOrig(false);
    expect(presign).toHaveBeenCalledWith("uf_archived_full");
    expect(store.origUrl).toBe("https://oss.example.com/presigned/recording.mp4?sig=abc");
  });

  it("renders a single OriginalRecordingBar in review mode Stage", async () => {
    const doc: ReviewDoc = {
      schema: 3,
      scope: { project: "inbox" },
      items: [
        {
          id: "IN-4",
          uid: "01J00000000000000000000004",
          kind: "issue",
          title: "Review mode recording item",
          time: { start: 4, end: 12 },
          clip: "/store/assets/u4/clip.mp4",
          cloud_permission: "owner",
          _session_context: {
            session_id: "20261204-120000",
            video: "/store/sessions/20261204-120000/recording.mp4",
            video_available: true,
            siblings: [],
          },
        },
      ],
    };

    const store = (mountedStore = new ReviewStore(makeHost(doc), { mode: "review", lang: "en" }));
    await store.load();
    el = document.body.appendChild(document.createElement("div"));
    root = createRoot(el);
    await act(async () =>
      root!.render(
        <StoreCtx.Provider value={store}>
          <Stage />
        </StoreCtx.Provider>,
      ),
    );
    expect(el.querySelectorAll("#origRecordingBar")).toHaveLength(1);

    await act(async () => {
      await store.openOrig(false);
    });
    expect(el.querySelectorAll("#origVideo")).toHaveLength(1);
  });

  it("omits data-rel on video .shot so macOS DragOverlay does not intercept video controls", async () => {
    const doc: ReviewDoc = {
      schema: 3,
      scope: { project: "inbox" },
      items: [
        {
          id: "IN-5",
          uid: "01J00000000000000000000005",
          kind: "issue",
          title: "Clip and screenshot item",
          frames: [{ path: "/store/assets/u5/1.png", t: 2 }],
          clip: "/store/assets/u5/clip.mp4",
        },
      ],
    };

    const store = (mountedStore = new ReviewStore(makeHost(doc), { mode: "item", itemId: "01J00000000000000000000005", lang: "en" }));
    await store.load();
    el = document.body.appendChild(document.createElement("div"));
    root = createRoot(el);
    await act(async () =>
      root!.render(
        <StoreCtx.Provider value={store}>
          <Attachment />
        </StoreCtx.Provider>,
      ),
    );

    // Image shot keeps data-rel for Finder/Terminal drag-out
    expect(el.querySelector("#mediaBox .shot")?.getAttribute("data-rel")).toBe("/store/assets/u5/1.png");
    // Video strip chip carries data-rel for drag-out
    expect(el.querySelector(".th.vid")?.getAttribute("data-rel")).toBe("/store/assets/u5/clip.mp4");

    // Switch active media to the clip video
    await act(async () => {
      const clip = store.mediaItems(store.item!).find((m) => m.kind === "clip")!;
      store.selectMedia(clip.src);
    });

    expect(el.querySelector("#mediaBox video")).not.toBeNull();
    expect(el.querySelector("#mediaBox .shot")?.hasAttribute("data-rel")).toBe(false);
  });

  it("wires Open in New Window and macOS-only Full Screen buttons to host.openVideo with raw path and time", async () => {
    const opened: OpenVideoRequest[] = [];
    const doc: ReviewDoc = {
      schema: 3,
      scope: { project: "inbox" },
      items: [
        {
          id: "IN-6",
          uid: "01J00000000000000000000006",
          kind: "issue",
          title: "Cross-display video",
          time: { start: 10, end: 25 },
          clip: "/store/assets/u6/clip.mp4",
          cloud_permission: "owner",
          _session_context: {
            session_id: "20261208-100000",
            video: "/store/sessions/20261208-100000/recording.mp4",
            video_available: true,
            video_file_id: "uf_orig_6",
            siblings: [
              { uid: "01J00000000000000000000006", id: "IN-6", title: "Cross-display video", state: "todo", time: { start: 10, end: 25 } },
            ],
          },
        },
      ],
    };

    const host: BlurtHost = {
      ...makeHost(doc),
      openVideo: (req) => opened.push(req),
    };
    const store = (mountedStore = new ReviewStore(host, { mode: "item", itemId: "01J00000000000000000000006", lang: "en" }));
    await store.load();
    el = document.body.appendChild(document.createElement("div"));
    root = createRoot(el);
    await act(async () =>
      root!.render(
        <StoreCtx.Provider value={store}>
          <Attachment />
        </StoreCtx.Provider>,
      ),
    );

    const clipWinBtn = el.querySelector<HTMLButtonElement>("#mediaOpenWindow");
    const clipFsBtn = el.querySelector<HTMLButtonElement>("#mediaFullScreen");
    const origWinBtn = el.querySelector<HTMLButtonElement>("#origOpenWindow");
    const origFsBtn = el.querySelector<HTMLButtonElement>("#origFullScreen");
    expect(clipWinBtn).not.toBeNull();
    expect(clipFsBtn).not.toBeNull();
    expect(origWinBtn).not.toBeNull();
    expect(origFsBtn).not.toBeNull();

    const pauseSpy = vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    try {
      await act(async () => clipWinBtn!.click());
      await act(async () => clipFsBtn!.click());
      await act(async () => origWinBtn!.click());
      expect(pauseSpy).toHaveBeenCalledTimes(2);
    } finally {
      pauseSpy.mockRestore();
    }

    expect(opened[0]).toMatchObject({ kind: "clip", path: "/store/assets/u6/clip.mp4", title: "Cross-display video" });
    expect(opened[0].fullscreen).toBeUndefined();
    expect(opened[1]).toMatchObject({ kind: "clip", path: "/store/assets/u6/clip.mp4", fullscreen: true });
    expect(opened[2]).toMatchObject({
      kind: "orig",
      path: "/store/sessions/20261208-100000/recording.mp4",
      fileId: "uf_orig_6",
      time: 8.5,
      siblings: [{ uid: "01J00000000000000000000006", id: "IN-6", title: "Cross-display video", start: 10, end: 25, discarded: false }],
    });
  });

  it("gates host.openVideo in createMacosHost on info.methods", () => {
    const postMessage = vi.fn();
    const mkWin = (methods: string[]) =>
      ({
        location: { search: "", protocol: "yapper-app:" },
        webkit: { messageHandlers: { blurt: { postMessage } } },
        blurtHostInfo: { host: "macos", methods },
      }) as unknown as Window;

    const oldHost = createMacosHost(mkWin(["reveal", "download"]));
    expect(oldHost.openVideo).toBeUndefined();

    const newHost = createMacosHost(mkWin(["reveal", "openVideo"]));
    expect(typeof newHost.openVideo).toBe("function");
    newHost.openVideo!({ kind: "clip", path: "/tmp/a.mp4", fullscreen: true });
    expect(postMessage).toHaveBeenCalledWith({
      id: 0,
      method: "openVideo",
      params: { kind: "clip", path: "/tmp/a.mp4", fullscreen: true },
    });
  });
});
