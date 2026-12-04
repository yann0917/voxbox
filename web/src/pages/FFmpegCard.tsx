import { useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { FileVideo } from "lucide-react";
import {
  FF_SOURCE_LABEL,
  saveFFmpegDir,
  startFFmpegDownload,
  stopFFmpegDownload,
  useFFmpeg,
  type FFmpegInfo,
} from "../lib/ffmpeg";
import {
  Button,
  Card,
  CardBody,
  CardHeader,
  Field,
  Input,
  ProgressBar,
  SignalDot,
  useToast,
} from "../ui";

const fmtBytes = (n: number) => {
  if (n >= 1 << 30) return `${(n / (1 << 30)).toFixed(1)} GB`;
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`;
  if (n >= 1 << 10) return `${(n / (1 << 10)).toFixed(0)} KB`;
  return `${n} B`;
};

/** 状态行：纯色状态点 + 结论 + 补充说明（卡体首行，不用 aside 窄槽）。 */
function StatusLine({ info }: { info: FFmpegInfo }) {
  if (info.status === "ok") {
    const src = info.source ? FF_SOURCE_LABEL[info.source] : "";
    return (
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm">
        <SignalDot tone="meter" />
        <span className="text-fg">可用{src ? `（${src}）` : ""}</span>
        {info.version && <span className="text-xs text-muted">版本 {info.version}</span>}
      </div>
    );
  }
  if (info.status === "partial") {
    return (
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm">
        <SignalDot tone="accent" />
        <span className="text-fg">已找到 ffmpeg，缺 ffprobe</span>
        <span className="text-xs text-warn">探测类功能不可用，请补全安装或换完整版目录</span>
      </div>
    );
  }
  return (
    <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm">
      <SignalDot tone="danger" />
      <span className="text-fg">未安装</span>
      <span className="text-xs text-muted">剪辑、格式转换、烧录等本地处理依赖 FFmpeg</span>
    </div>
  );
}

/** FFmpeg 卡：解析状态、一键下载、自定义目录。本地环境 Tab 内，数据保存位置之后。 */
export default function FFmpegCard() {
  const { toast } = useToast();
  const qc = useQueryClient();
  const { data: info, isLoading } = useFFmpeg();
  const [draft, setDraft] = useState<string | null>(null);

  const save = useMutation({
    mutationFn: (dir: string) => saveFFmpegDir(dir),
    onSuccess: (res) => {
      setDraft(null);
      toast({
        tone: "ok",
        title: "FFmpeg 目录已保存，即时生效",
        description:
          res.info.status !== "ok" ? "当前未解析到可用的 ffmpeg，请检查目录内容" : undefined,
      });
      void qc.invalidateQueries({ queryKey: ["ffmpeg"] });
    },
    onError: (e: Error) => toast({ tone: "error", title: "保存失败", description: e.message }),
  });

  const download = useMutation({
    mutationFn: startFFmpegDownload,
    onError: (e: Error) => toast({ tone: "error", title: "无法开始下载", description: e.message }),
  });

  const stop = useMutation({
    mutationFn: stopFFmpegDownload,
    onError: (e: Error) => toast({ tone: "error", title: "停止失败", description: e.message }),
  });

  if (isLoading || !info) {
    return (
      <Card>
        <CardHeader title="FFmpeg" icon={<FileVideo size={15} strokeWidth={1.75} />} />
        <CardBody className="text-sm text-muted">检测中…</CardBody>
      </Card>
    );
  }

  const dl = info.download;
  const downloading = dl?.status === "downloading" || dl?.status === "verifying";
  const failed = dl?.status === "failed";
  const pct =
    dl && dl.total_bytes > 0
      ? Math.min(100, Math.round((dl.downloaded_bytes / dl.total_bytes) * 100))
      : null;
  const customInvalid = info.custom_dir !== "" && info.source !== "custom" && info.status !== "ok";

  return (
    <Card>
      <CardHeader title="FFmpeg" icon={<FileVideo size={15} strokeWidth={1.75} />} />
      <CardBody className="space-y-4">
        <StatusLine info={info} />
        {info.status === "ok" && info.dir && (
          <p className="break-all font-mono text-xs text-muted">{info.dir}</p>
        )}

        {info.status !== "ok" && info.can_download && (
          <div className="space-y-3">
            <p className="text-xs text-muted">
              一键下载静态构建（{info.platform}）到应用数据目录，无需系统安装；下载完成后自动生效。
            </p>
            {downloading && (
              <div className="space-y-1.5">
                <ProgressBar value={pct ?? 0} active />
                <p className="text-xs text-muted">
                  {dl?.status === "verifying"
                    ? "校验并落位中…"
                    : `${fmtBytes(dl?.downloaded_bytes ?? 0)}${pct !== null ? ` / ${pct}%` : ""}`}
                </p>
              </div>
            )}
            {failed && dl?.error && <p className="text-xs text-danger">{dl.error}</p>}
            {downloading ? (
              <Button variant="secondary" loading={stop.isPending} onClick={() => stop.mutate()}>
                停止下载
              </Button>
            ) : (
              <Button variant="primary" loading={download.isPending} onClick={() => download.mutate()}>
                {failed ? "重试下载" : "一键下载"}
              </Button>
            )}
          </div>
        )}

        {info.status !== "ok" && !info.can_download && (
          <p className="text-xs text-muted">
            当前平台（{info.platform}）没有内置下载源，请用系统包管理器安装：
            <code className="font-mono">brew install ffmpeg</code> 或{" "}
            <code className="font-mono">apt install ffmpeg</code>
            ，装好后回到本页即可识别。
          </p>
        )}

        <Field
          label="自定义目录"
          hint="FFmpeg 所在目录（含 ffmpeg 可执行文件）；填写后优先使用，保存即时生效"
        >
          {({ id, ...rest }) => (
            <Input
              id={id}
              value={draft ?? info.custom_dir}
              placeholder={info.platform.startsWith("win") ? "如 C:\\ffmpeg\\bin" : "如 /opt/homebrew/bin"}
              className="font-mono"
              onChange={(e) => setDraft(e.target.value)}
              {...rest}
            />
          )}
        </Field>
        {customInvalid && (
          <p className="text-xs text-warn">
            已配置的自定义目录未找到可用的 ffmpeg，当前按自动解析回退，可修正后重新保存。
          </p>
        )}
        <Button
          variant="secondary"
          loading={save.isPending}
          disabled={draft === null || draft.trim() === info.custom_dir}
          onClick={() => save.mutate(draft!.trim())}
        >
          保存目录
        </Button>
      </CardBody>
    </Card>
  );
}
