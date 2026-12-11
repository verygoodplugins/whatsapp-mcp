"""Tests for rendering media as image content.

The gap these cover: download_media hands back a file path, which a client
without filesystem access cannot open, so media was unreachable for it. The
rendering path has to stay honest about what it cannot do — silently returning
nothing would look identical to "there is no media".
"""

import subprocess

import pytest

import media_preview


def _write(path, data=b"x"):
    path.write_bytes(data)
    return path


def test_audio_is_rejected_with_a_pointer_to_the_transcript(tmp_path):
    voice_note = _write(tmp_path / "audio_1.ogg")
    with pytest.raises(media_preview.PreviewError) as excinfo:
        media_preview.render_preview(voice_note)
    assert "transcribe_audio" in str(excinfo.value)


def test_missing_file_is_reported(tmp_path):
    with pytest.raises(media_preview.PreviewError) as excinfo:
        media_preview.render_preview(tmp_path / "gone.jpg")
    assert "not found" in str(excinfo.value).lower()


def test_small_image_passes_through_without_ffmpeg(tmp_path, monkeypatch):
    monkeypatch.setattr(media_preview.shutil, "which", lambda _: None)
    image = _write(tmp_path / "image_1.png", b"\x89PNG\r\n\x1a\npng-bytes")
    data, image_format = media_preview.render_preview(image)
    assert data == b"\x89PNG\r\n\x1a\npng-bytes"
    assert image_format == "png"


def test_jpg_suffix_is_normalised_to_jpeg(tmp_path, monkeypatch):
    monkeypatch.setattr(media_preview.shutil, "which", lambda _: None)
    image = _write(tmp_path / "image_1.jpg", b"\xff\xd8\xffjpeg-bytes")
    _, image_format = media_preview.render_preview(image)
    assert image_format == "jpeg"


@pytest.mark.parametrize(
    ("data", "expected_format"),
    [
        (b"\xff\xd8\xffjpeg", "jpeg"),
        (b"\x89PNG\r\n\x1a\npng", "png"),
        (b"GIF89agif", "gif"),
        (b"RIFF\x00\x00\x00\x00WEBPwebp", "webp"),
    ],
)
def test_image_format_from_bytes_recognises_supported_formats(data, expected_format):
    assert media_preview.image_format_from_bytes(data) == expected_format


def test_unknown_jpg_bytes_without_ffmpeg_are_rejected(tmp_path, monkeypatch):
    monkeypatch.setattr(media_preview.shutil, "which", lambda _: None)
    image = _write(tmp_path / "generated.jpg", b"not an image")
    with pytest.raises(media_preview.PreviewError, match="not a supported image"):
        media_preview.render_preview(image)


def test_file_that_grows_after_size_check_is_not_returned_without_ffmpeg(tmp_path, monkeypatch):
    monkeypatch.setattr(media_preview.shutil, "which", lambda _: None)
    image = _write(tmp_path / "generated.jpg", b"\x89PNG\r\n\x1a\nsmall")
    original_stat = media_preview.Path.stat
    size_checks = 0

    def grow_before_read(path, *args, **kwargs):
        nonlocal size_checks
        result = original_stat(path, *args, **kwargs)
        if path == image:
            size_checks += 1
            if size_checks == 2:
                with open(image, "ab") as media_file:
                    media_file.write(b"0" * media_preview.MAX_PASSTHROUGH_BYTES)
        return result

    monkeypatch.setattr(media_preview.Path, "stat", grow_before_read)
    with pytest.raises(media_preview.PreviewError, match="size worth returning"):
        media_preview.render_preview(image)


def test_large_file_without_ffmpeg_fails_loudly(tmp_path, monkeypatch):
    monkeypatch.setattr(media_preview.shutil, "which", lambda _: None)
    image = _write(tmp_path / "image_1.jpg", b"0" * (media_preview.MAX_PASSTHROUGH_BYTES + 1))
    with pytest.raises(media_preview.PreviewError) as excinfo:
        media_preview.render_preview(image)
    assert "ffmpeg" in str(excinfo.value)


def test_video_without_ffmpeg_fails_loudly(tmp_path, monkeypatch):
    monkeypatch.setattr(media_preview.shutil, "which", lambda _: None)
    video = _write(tmp_path / "video_1.mp4")
    with pytest.raises(media_preview.PreviewError):
        media_preview.render_preview(video)


def test_scale_filter_never_enlarges():
    assert "force_original_aspect_ratio=decrease" in media_preview.scale_filter(800)
    assert "min(800,iw)" in media_preview.scale_filter(800)


def test_command_takes_a_single_frame_so_video_and_image_share_one_path(tmp_path):
    command = media_preview.ffmpeg_command(tmp_path / "in.mp4", tmp_path / "out.jpg", 640)
    assert command[:2] == ["ffmpeg", "-v"]
    assert "-frames:v" in command and command[command.index("-frames:v") + 1] == "1"
    assert media_preview.scale_filter(640) in command


def test_rendered_bytes_are_returned_and_the_temp_file_is_cleaned_up(tmp_path, monkeypatch):
    monkeypatch.setattr(media_preview.shutil, "which", lambda _: "/usr/bin/ffmpeg")
    source = _write(tmp_path / "video_1.mp4")
    work_dir = tmp_path / "work"
    work_dir.mkdir()

    def fake_run(command, **kwargs):
        assert kwargs["stdin"] is subprocess.DEVNULL
        assert kwargs["timeout"] == media_preview.FFMPEG_TIMEOUT_SECONDS
        assert kwargs["shell"] is False
        destination = media_preview.Path(command[-1])
        destination.write_bytes(b"rendered-jpeg")
        return subprocess.CompletedProcess(command, 0, b"", b"")

    monkeypatch.setattr(media_preview.subprocess, "run", fake_run)
    data, image_format = media_preview.render_preview(source, work_dir=work_dir)
    assert (data, image_format) == (b"rendered-jpeg", "jpeg")
    assert list(work_dir.iterdir()) == []


def test_render_timeout_is_reported_and_the_temp_file_is_cleaned_up(tmp_path, monkeypatch):
    monkeypatch.setattr(media_preview.shutil, "which", lambda _: "/usr/bin/ffmpeg")
    source = _write(tmp_path / "video_1.mp4")
    work_dir = tmp_path / "work"
    work_dir.mkdir()

    def fake_run(command, **_kwargs):
        media_preview.Path(command[-1]).write_bytes(b"partial-preview")
        raise subprocess.TimeoutExpired(command, media_preview.FFMPEG_TIMEOUT_SECONDS)

    monkeypatch.setattr(media_preview.subprocess, "run", fake_run)
    with pytest.raises(media_preview.PreviewError, match="within 60 seconds"):
        media_preview.render_preview(source, work_dir=work_dir)
    assert list(work_dir.iterdir()) == []


@pytest.mark.parametrize("max_dimension", [0, -1, 2049, 1.5, True])
def test_invalid_max_dimension_is_rejected(max_dimension):
    with pytest.raises(media_preview.PreviewError, match="1 to 2048"):
        media_preview.validate_max_dimension(max_dimension)


def test_ffmpeg_failure_surfaces_its_reason(tmp_path, monkeypatch):
    monkeypatch.setattr(media_preview.shutil, "which", lambda _: "/usr/bin/ffmpeg")
    source = _write(tmp_path / "document_1.pdf")

    def fake_run(command, **_kwargs):
        return subprocess.CompletedProcess(command, 1, b"", b"Invalid data found")

    monkeypatch.setattr(media_preview.subprocess, "run", fake_run)
    with pytest.raises(media_preview.PreviewError) as excinfo:
        media_preview.render_preview(source)
    assert "Invalid data found" in str(excinfo.value)


def _pdf(page_count):
    """A small valid PDF with one line of text on each page."""
    objects = [b"<< /Type /Catalog /Pages 2 0 R >>"]
    kids = " ".join(f"{3 + 2 * i} 0 R" for i in range(page_count))
    objects.append(f"<< /Type /Pages /Kids [{kids}] /Count {page_count} >>".encode())
    font = 3 + 2 * page_count
    for i in range(page_count):
        stream = f"BT /F1 24 Tf 20 60 Td (page {i + 1}) Tj ET".encode()
        objects.append(
            f"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 100] /Contents {4 + 2 * i} 0 R "
            f"/Resources << /Font << /F1 {font} 0 R >> >> >>".encode()
        )
        objects.append(b"<< /Length %d >>\nstream\n" % len(stream) + stream + b"\nendstream")
    objects.append(b"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
    out = bytearray(b"%PDF-1.4\n")
    offsets = []
    for number, body in enumerate(objects, 1):
        offsets.append(len(out))
        out += b"%d 0 obj\n" % number + body + b"\nendobj\n"
    xref = len(out)
    out += b"xref\n0 %d\n0000000000 65535 f \n" % (len(objects) + 1)
    out += b"".join(b"%010d 00000 n \n" % offset for offset in offsets)
    out += b"trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n" % (len(objects) + 1, xref)
    return bytes(out)


@pytest.mark.parametrize(
    ("data", "expected"),
    [
        (b"%PDF-1.7\n...", True),
        (b"\xef\xbb\xbfjunk before the header %PDF-1.4\n", True),
        (b"x" * 1100 + b"%PDF-1.4", False),
        (b"\xff\xd8\xff\xe0jpeg", False),
    ],
)
def test_pdfs_are_recognised_by_their_header_not_their_name(tmp_path, data, expected):
    assert media_preview.is_pdf(_write(tmp_path / "document_1", data)) is expected


def test_is_pdf_is_false_for_a_missing_file(tmp_path):
    assert media_preview.is_pdf(tmp_path / "gone.pdf") is False


@pytest.mark.parametrize(
    ("page", "pages", "expected"),
    [(1, 7, 1), (7, 7, 7), (-1, 7, 7), (-7, 7, 1), (1, 1, 1), (-1, 1, 1)],
)
def test_pdf_pages_count_from_the_start_or_the_end(page, pages, expected):
    assert media_preview.resolve_pdf_page(page, pages) == expected


@pytest.mark.parametrize(("page", "pages"), [(0, 7), (8, 7), (-8, 7), (True, 7), (2, 1)])
def test_a_page_the_pdf_does_not_have_is_refused(page, pages):
    with pytest.raises(media_preview.PreviewError):
        media_preview.resolve_pdf_page(page, pages)


def test_out_of_range_page_says_how_many_pages_there_are():
    with pytest.raises(
        media_preview.PreviewError, match="This PDF has 7 pages: ask for page 1 to 7, or -1 for the last"
    ):
        media_preview.resolve_pdf_page(9, 7)


def _completed(returncode=0, stdout=b"", stderr=b""):
    return subprocess.CompletedProcess(args=[], returncode=returncode, stdout=stdout, stderr=stderr)


def test_page_count_comes_from_pdfinfo(tmp_path, monkeypatch):
    info = b"Producer:        iOS Version 26.6.1 Quartz PDFContext\nPages:           7\nEncrypted:       no\n"
    monkeypatch.setattr(media_preview.subprocess, "run", lambda *_a, **_k: _completed(stdout=info))
    assert media_preview.pdf_page_count(tmp_path / "doc.pdf") == 7


def test_password_protected_pdf_is_reported_as_such(tmp_path, monkeypatch):
    monkeypatch.setattr(
        media_preview.subprocess,
        "run",
        lambda *_a, **_k: _completed(returncode=1, stderr=b"Command Line Error: Incorrect password\n"),
    )
    with pytest.raises(media_preview.PreviewError, match="password-protected"):
        media_preview.pdf_page_count(tmp_path / "doc.pdf")


def test_pdf_without_poppler_fails_loudly(tmp_path, monkeypatch):
    monkeypatch.setattr(media_preview.shutil, "which", lambda _: None)
    with pytest.raises(media_preview.PreviewError, match="poppler-utils"):
        media_preview.render_pdf_page(_write(tmp_path / "doc.pdf", _pdf(1)))


def test_pdf_render_failure_surfaces_its_reason(tmp_path, monkeypatch):
    def fake_run(command, **_kwargs):
        if command[0] == "pdfinfo":
            return _completed(stdout=b"Pages: 2\n")
        return _completed(returncode=99, stderr=b"Syntax Error: broken page")

    monkeypatch.setattr(media_preview.shutil, "which", lambda name: f"/usr/bin/{name}")
    monkeypatch.setattr(media_preview.subprocess, "run", fake_run)
    with pytest.raises(media_preview.PreviewError, match="page 2 of this PDF: Syntax Error: broken page"):
        media_preview.render_pdf_page(_write(tmp_path / "doc.pdf", _pdf(2)), page=-1)


def test_pdf_render_timeout_is_reported(tmp_path, monkeypatch):
    def slow(command, **kwargs):
        raise subprocess.TimeoutExpired(command, kwargs["timeout"])

    monkeypatch.setattr(media_preview.shutil, "which", lambda name: f"/usr/bin/{name}")
    monkeypatch.setattr(media_preview.subprocess, "run", slow)
    with pytest.raises(media_preview.PreviewError, match="within 60 seconds"):
        media_preview.render_pdf_page(_write(tmp_path / "doc.pdf", _pdf(1)))


@pytest.mark.skipif(not media_preview.pdf_tools_available(), reason="poppler-utils is not installed")
def test_a_real_pdf_page_renders_as_a_scaled_jpeg(tmp_path):
    work_dir = tmp_path / "work"
    work_dir.mkdir()
    document = _write(tmp_path / "doc.pdf", _pdf(3))

    data, number, pages = media_preview.render_pdf_page(document, page=-1, max_dimension=120, work_dir=work_dir)

    assert (number, pages) == (3, 3)
    assert data.startswith(b"\xff\xd8\xff")
    # A 200x100 pt page fitted to 120 px (pdftoppm rounds the short edge up):
    # the JPEG frame header holds the height, then the width.
    frame = data.index(b"\xff\xc0")
    height, width = int.from_bytes(data[frame + 5 : frame + 7]), int.from_bytes(data[frame + 7 : frame + 9])
    assert width == 120
    assert 60 <= height <= 61
    assert list(work_dir.iterdir()) == []
