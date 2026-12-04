import { Link } from "react-router-dom";
import { TriangleAlert } from "lucide-react";
import { useFFmpeg } from "../lib/ffmpeg";

/** FFmpeg 缺失横幅：剪辑/格式转换/工作流等本地 ffmpeg 消费页挂载时检测，
 *  未安装或缺 ffprobe 时给一行可定位的提示 + 深链设置页；就绪时零渲染。 */
export default function FFmpegGate() {
  const { data: info } = useFFmpeg();
  if (!info || info.status === "ok") return null;

  return (
    <div
      className={`mb-4 flex flex-wrap items-center gap-x-2 gap-y-1 rounded-lg border px-3 py-2 text-sm ${
        info.status === "missing"
          ? "border-danger/30 bg-danger/8 text-fg"
          : "border-warn/30 bg-warn/8 text-fg"
      }`}
      role="alert"
    >
      <TriangleAlert
        size={15}
        strokeWidth={1.75}
        className={info.status === "missing" ? "text-danger" : "text-warn"}
      />
      <span>
        {info.status === "missing"
          ? "本机未安装 FFmpeg，此页的本地处理无法执行。"
          : "FFmpeg 缺少 ffprobe，此页需要探测媒体信息的功能无法执行。"}
      </span>
      <Link to="/settings?tab=local" className="text-accent underline-offset-2 hover:underline">
        前往设置一键下载
      </Link>
    </div>
  );
}
