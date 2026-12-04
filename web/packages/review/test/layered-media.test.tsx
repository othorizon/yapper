// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import { ReviewStore } from "../src/store";
import type { BlurtHost, ReviewDoc } from "../src/host";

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
});
