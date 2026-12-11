"""Render WhatsApp media as image content a client can actually look at.

``download_media`` only hands back a local file path. A client that speaks MCP
but has no filesystem — Claude Desktop, a claude.ai chat — cannot open that
path, so images and videos are unreachable for it even though the server has
full access to the messages.

This module turns a media file into JPEG bytes: an image as itself, a video as
its first frame, a PDF one page at a time (poppler's pdftoppm), which works for
scanned documents with no text in them too. Everything is downscaled first,
because a single modern phone photo is several megabytes and would flood the
context of whatever asked for it.
"""

import shutil
import subprocess
import tempfile
from pathlib import Path

# Voice notes are handled by transcription, not by rendering.
AUDIO_SUFFIXES = frozenset({".ogg", ".opus", ".m4a", ".mp3", ".wav", ".aac", ".amr"})

# Cap for handing a file back untouched when ffmpeg is unavailable. Above this
# an image is large enough that returning it unscaled is the wrong answer.
MAX_PASSTHROUGH_BYTES = 4_000_000

DEFAULT_MAX_DIMENSION = 1024
MIN_MAX_DIMENSION = 1
MAX_MAX_DIMENSION = 2048
FFMPEG_TIMEOUT_SECONDS = 60
PDF_TIMEOUT_SECONDS = 60


class PreviewError(RuntimeError):
    """Media cannot be rendered as an image, with a reason worth showing."""


def is_audio(path: str | Path) -> bool:
    """True when the file is a voice note or other audio rather than a picture."""
    return Path(path).suffix.lower() in AUDIO_SUFFIXES


def ffmpeg_available() -> bool:
    return shutil.which("ffmpeg") is not None


def image_format_from_bytes(data: bytes) -> str | None:
    """Return the display format for a supported image signature, if any."""
    if data.startswith(b"\xff\xd8\xff"):
        return "jpeg"
    if data.startswith(b"\x89PNG\r\n\x1a\n"):
        return "png"
    if data.startswith((b"GIF87a", b"GIF89a")):
        return "gif"
    if data.startswith(b"RIFF") and data[8:12] == b"WEBP":
        return "webp"
    return None


def validate_max_dimension(max_dimension: int) -> None:
    """Reject preview dimensions outside the bounded, context-safe range."""
    if (
        not isinstance(max_dimension, int)
        or isinstance(max_dimension, bool)
        or not (MIN_MAX_DIMENSION <= max_dimension <= MAX_MAX_DIMENSION)
    ):
        raise PreviewError(f"max_dimension must be an integer from {MIN_MAX_DIMENSION} to {MAX_MAX_DIMENSION} pixels")


def scale_filter(max_dimension: int) -> str:
    """An ffmpeg filter that shrinks to fit a box but never enlarges."""
    return f"scale='min({max_dimension},iw)':'min({max_dimension},ih)':force_original_aspect_ratio=decrease"


def ffmpeg_command(source: Path, destination: Path, max_dimension: int) -> list[str]:
    """Build the render command.

    ``-frames:v 1`` takes the only frame a still image has and the first frame
    of a video, so one command covers both.
    """
    return [
        "ffmpeg",
        "-v",
        "error",
        "-y",
        "-i",
        str(source),
        "-frames:v",
        "1",
        "-vf",
        scale_filter(max_dimension),
        "-q:v",
        "4",
        str(destination),
    ]


def render_preview(
    path: str | Path,
    max_dimension: int = DEFAULT_MAX_DIMENSION,
    work_dir: str | Path | None = None,
) -> tuple[bytes, str]:
    """Return ``(image_bytes, image_format)`` for a media file.

    Raises:
        PreviewError: for audio, for media ffmpeg cannot read, and when no
            renderer is available and the file is too large to pass through.
    """
    source = Path(path)
    validate_max_dimension(max_dimension)
    if is_audio(source):
        raise PreviewError(
            "This message is audio, not an image. Use transcribe_audio, then read "
            "its stored transcript with list_messages."
        )
    if not source.is_file():
        raise PreviewError(f"Media file not found: {source}")

    if not ffmpeg_available():
        # The bridge gives images generated .jpg names, even when their bytes
        # are PNG, GIF, or WebP. Bound the read before trusting the magic bytes.
        if source.stat().st_size <= MAX_PASSTHROUGH_BYTES:
            with source.open("rb") as media_file:
                data = media_file.read(MAX_PASSTHROUGH_BYTES + 1)
            if len(data) <= MAX_PASSTHROUGH_BYTES:
                if image_format := image_format_from_bytes(data):
                    return data, image_format
        raise PreviewError("ffmpeg is required to render media that is not a supported image at a size worth returning")

    destination = Path(work_dir or source.parent) / f"{source.stem}.preview.jpg"
    try:
        result = subprocess.run(
            ffmpeg_command(source, destination, max_dimension),
            capture_output=True,
            check=False,
            shell=False,
            stdin=subprocess.DEVNULL,
            timeout=FFMPEG_TIMEOUT_SECONDS,
        )
        if result.returncode != 0 or not destination.exists():
            detail = result.stderr.decode(errors="replace").strip()[:200]
            raise PreviewError(f"Could not render this media as an image: {detail}")
        return destination.read_bytes(), "jpeg"
    except subprocess.TimeoutExpired as exc:
        raise PreviewError(f"Could not render this media within {FFMPEG_TIMEOUT_SECONDS} seconds") from exc
    finally:
        destination.unlink(missing_ok=True)


def is_pdf(path: str | Path) -> bool:
    """True when the file is a PDF, by its signature rather than its name."""
    try:
        with Path(path).open("rb") as media_file:
            # The header may follow up to 1 KiB of other bytes.
            return b"%PDF-" in media_file.read(1024)
    except OSError:
        return False


def pdf_tools_available() -> bool:
    return shutil.which("pdfinfo") is not None and shutil.which("pdftoppm") is not None


def resolve_pdf_page(page: int, pages: int) -> int:
    """The page number for a requested page: 1 is the first, -1 the last."""
    if not isinstance(page, int) or isinstance(page, bool):
        raise PreviewError("page must be an integer")
    if pages < 1:
        raise PreviewError("This PDF has no pages")
    number = page if page > 0 else pages + 1 + page
    if page == 0 or not 1 <= number <= pages:
        noun = "page" if pages == 1 else "pages"
        raise PreviewError(f"This PDF has {pages} {noun}: ask for page 1 to {pages}, or -1 for the last")
    return number


def _run_pdf_tool(command: list[str]) -> subprocess.CompletedProcess:
    try:
        return subprocess.run(
            command,
            capture_output=True,
            check=False,
            shell=False,
            stdin=subprocess.DEVNULL,
            timeout=PDF_TIMEOUT_SECONDS,
        )
    except subprocess.TimeoutExpired as exc:
        raise PreviewError(f"Could not read this PDF within {PDF_TIMEOUT_SECONDS} seconds") from exc


def pdf_page_count(source: Path) -> int:
    """The number of pages, from pdfinfo."""
    result = _run_pdf_tool(["pdfinfo", str(source)])
    if result.returncode != 0:
        detail = result.stderr.decode(errors="replace").strip()[:200]
        if "password" in detail.lower():
            raise PreviewError("This PDF is password-protected, so it cannot be shown")
        raise PreviewError(f"Could not open this PDF: {detail}")
    for line in result.stdout.decode(errors="replace").splitlines():
        name, _, value = line.partition(":")
        if name == "Pages" and value.strip().isdigit():
            return int(value)
    raise PreviewError("Could not tell how many pages this PDF has")


def render_pdf_page(
    path: str | Path,
    page: int = 1,
    max_dimension: int = DEFAULT_MAX_DIMENSION,
    work_dir: str | Path | None = None,
) -> tuple[bytes, int, int]:
    """Return ``(jpeg_bytes, page_number, page_count)`` for one page of a PDF.

    ``page`` counts from 1, or from the end when negative (-1 is the last). The
    page is scaled so its longest edge is ``max_dimension`` pixels.

    Raises:
        PreviewError: when poppler is missing, the PDF cannot be opened (damaged
            or password-protected), it has no such page, or rendering fails.
    """
    source = Path(path)
    validate_max_dimension(max_dimension)
    if not source.is_file():
        raise PreviewError(f"Media file not found: {source}")
    if not pdf_tools_available():
        raise PreviewError("poppler-utils (pdfinfo and pdftoppm) is required to show a PDF")

    pages = pdf_page_count(source)
    number = resolve_pdf_page(page, pages)
    with tempfile.TemporaryDirectory(dir=work_dir) as out_dir:
        prefix = Path(out_dir) / "page"
        result = _run_pdf_tool(
            [
                "pdftoppm",
                "-f",
                str(number),
                "-l",
                str(number),
                "-singlefile",
                "-jpeg",
                "-jpegopt",
                "quality=85",
                "-scale-to",
                str(max_dimension),
                str(source),
                str(prefix),
            ]
        )
        output = prefix.with_suffix(".jpg")
        if result.returncode != 0 or not output.exists():
            detail = result.stderr.decode(errors="replace").strip()[:200]
            raise PreviewError(f"Could not render page {number} of this PDF: {detail}")
        return output.read_bytes(), number, pages
