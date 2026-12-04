// FFmpeg 运行期状态：设置卡与各页横幅共用一个查询缓存；下载进度由 WS ffmpeg
// 事件驱动（setQueryData patch），终态回源重取权威信息。
import { useEffect } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { fetchJSON } from "./api";
import { onTaskEvent } from "./ws";

/** FFmpeg 托管下载进度（WS 事件与 GET 载荷同形）。 */
export interface FFmpegProg {
  status: "idle" | "downloading" | "verifying" | "failed";
  downloaded_bytes: number;
  total_bytes: number;
  error?: string;
}

/** GET /api/ffmpeg 载荷：解析链结果 + 托管目录/平台能力。 */
export interface FFmpegInfo {
  status: "ok" | "partial" | "missing";
  source?: "system" | "custom" | "managed";
  dir?: string;
  ffmpeg?: string;
  ffprobe?: string;
  version?: string;
  custom_dir: string;
  managed_dir: string;
  platform: string;
  can_download: boolean;
  download?: FFmpegProg;
}

export const getFFmpeg = () => fetchJSON<FFmpegInfo>("/api/ffmpeg");
export const saveFFmpegDir = (dir: string) =>
  fetchJSON<{ ok: boolean; info: FFmpegInfo }>("/api/ffmpeg", {
    method: "PUT",
    body: JSON.stringify({ dir }),
  });
export const startFFmpegDownload = () => fetchJSON("/api/ffmpeg/download", { method: "POST" });
export const stopFFmpegDownload = () => fetchJSON("/api/ffmpeg/stop", { method: "POST" });

/** 来源 → 展示名。 */
export const FF_SOURCE_LABEL: Record<NonNullable<FFmpegInfo["source"]>, string> = {
  system: "系统安装",
  custom: "自定义目录",
  managed: "应用下载",
};

/** 共享查询：任何挂载了横幅/设置卡的页面共用缓存；WS 进度直接 patch，终态失效重取。 */
export function useFFmpeg() {
  const qc = useQueryClient();
  useEffect(
    () =>
      onTaskEvent((ev) => {
        if (ev.type === "ffmpeg") {
          const st = (ev.status as FFmpegProg["status"] | undefined) ?? "idle";
          qc.setQueryData<FFmpegInfo>(["ffmpeg"], (old) =>
            old
              ? {
                  ...old,
                  download: {
                    status: st,
                    downloaded_bytes: ev.downloaded_bytes ?? 0,
                    total_bytes: ev.total_bytes ?? 0,
                    error: ev.error,
                  },
                }
              : old,
          );
          if (st === "idle") {
            // 下载成功/停止后的终态：进度落定，重取权威信息（版本/路径/来源）
            void qc.invalidateQueries({ queryKey: ["ffmpeg"] });
          }
        } else if (ev.type === "ffmpeg.snapshot" && ev.download) {
          qc.setQueryData<FFmpegInfo>(["ffmpeg"], (old) =>
            old ? { ...old, download: ev.download } : old,
          );
        }
      }),
    [qc],
  );
  return useQuery({ queryKey: ["ffmpeg"], queryFn: getFFmpeg, staleTime: 30_000 });
}
