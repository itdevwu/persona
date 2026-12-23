// Photos that came with a message as `<attached_images>` paths. A single preview takes its shape from the loaded image.
// The machine's thumbnail falls back to the file itself and a failed load tries again (ChatPicture.tsx); a click opens
// the full image in the viewer, also from the placeholder of a photo that did not come.
import { useState } from "react";
import { fileDownloadURL, fileThumbURL } from "../../lib/api";
import { getSession } from "../../lib/store";
import { imageAspectRatio, useIntrinsicImageSize } from "../../ui/use-intrinsic-image-size";
import { ChatPicture } from "./ChatPicture";
import { ImageViewer } from "./LazyImageViewer";
import { PhotoGrid } from "./PhotoGrid";
import { t } from "../../i18n";

const THUMB_SIZE = 512;

export interface AttachedPhotosProps {
  paths: string[];
  mid: string;
  sid: string;
  /** An explicit directory skips the default panel's session lookup. */
  cwd?: string;
  /** A panel with its own file resources supplies both resolvers and needs no session lookup. */
  resolveThumbURL?: (path: string, size: number) => string;
  resolveDownloadURL?: (path: string, options: { inline?: boolean }) => string;
}

export function AttachedPhotos({ paths, mid, sid, cwd: controlledCWD, resolveThumbURL, resolveDownloadURL }: AttachedPhotosProps) {
  const [open, setOpen] = useState<number | null>(null);
  const single = paths.length === 1;
  const cwd = controlledCWD ?? (resolveThumbURL && resolveDownloadURL ? undefined : getSession(mid, sid)?.cwd);
  const thumbURL = (path: string) => resolveThumbURL ? resolveThumbURL(path, THUMB_SIZE) : fileThumbURL(mid, path, cwd, THUMB_SIZE);
  const downloadURL = (path: string) => resolveDownloadURL ? resolveDownloadURL(path, { inline: true }) : fileDownloadURL(mid, path, cwd, { inline: true });
  // a lone photo's shape, from whichever of its sources loaded (both are the same picture)
  const { size, imageProps } = useIntrinsicImageSize(single ? thumbURL(paths[0]) : undefined);
  if (!paths.length) return null;
  return (
    <div className="flex w-full flex-col" data-attached-photos>
      <PhotoGrid
        pictures={paths.map((path, i) => ({
          key: path,
          title: path,
          label: t("chat-attachedphotos.photo", { n: i + 1 }),
          open: () => setOpen(i),
          ratio: imageAspectRatio(size),
          draw: (
            <ChatPicture
              kind="attached"
              mid={resolveThumbURL && resolveDownloadURL ? undefined : mid}
              sources={[{ url: thumbURL(path), stage: "thumb" }, { url: downloadURL(path), stage: "original" }]}
              imgRef={single ? imageProps.ref : undefined}
              onLoad={single ? imageProps.onLoad : undefined}
              alt=""
              loading="lazy"
              decoding="async"
              className={single ? "size-full object-contain" : "size-full object-cover"}
            />
          ),
        }))}
      />
      {open !== null && (
        <ImageViewer images={paths.map((path) => ({ id: path, src: downloadURL(path) }))} start={open} onClose={() => setOpen(null)} />
      )}
    </div>
  );
}
