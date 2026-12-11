"""Tool-level media preview coverage."""

import base64

import pytest
from mcp.server.fastmcp.exceptions import ToolError

import main
import media_preview


def test_view_media_returns_mcp_image_content(tmp_path, monkeypatch):
    source = tmp_path / "photo.png"
    source.write_bytes(b"source-bytes")
    monkeypatch.setattr(main, "whatsapp_download_media", lambda *_args: str(source))
    monkeypatch.setattr(media_preview, "render_preview", lambda *_args, **_kwargs: (b"image-bytes", "png"))

    image = main.view_media("message-1", "chat@g.us")

    assert image.to_image_content().type == "image"
    assert image.to_image_content().mimeType == "image/png"
    assert base64.b64decode(image.to_image_content().data) == b"image-bytes"


def test_view_media_rejects_invalid_dimension_before_download(monkeypatch):
    def should_not_download(*_args):
        raise AssertionError("invalid input must not download media")

    monkeypatch.setattr(main, "whatsapp_download_media", should_not_download)

    result = main.view_media("message-1", "chat@g.us", max_dimension=2049)

    assert result == {
        "success": False,
        "message": "max_dimension must be an integer from 1 to 2048 pixels",
    }


@pytest.mark.asyncio
async def test_view_media_mcp_uses_png_mime_for_png_bytes_in_generated_jpg(tmp_path, monkeypatch):
    png_bytes = base64.b64decode(
        "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADElEQVR42mNk+M/wHwAF/gL+9qMyAAAAAElFTkSuQmCC"
    )
    source = tmp_path / "generated.jpg"
    source.write_bytes(png_bytes)
    monkeypatch.setattr(main, "whatsapp_download_media", lambda *_args: str(source))
    monkeypatch.setattr(media_preview.shutil, "which", lambda _: None)

    content = (await main.mcp.call_tool("view_media", {"message_id": "message-1", "chat_jid": "chat@g.us"}))[0]

    assert content.type == "image"
    assert content.mimeType == "image/png"
    assert base64.b64decode(content.data) == png_bytes


@pytest.mark.parametrize("max_dimension", [True, "1024", 1.5])
async def test_view_media_mcp_rejects_coerced_dimensions_before_download(monkeypatch, max_dimension):
    download_calls = 0

    def should_not_download(*_args):
        nonlocal download_calls
        download_calls += 1
        raise AssertionError("invalid MCP input must not download media")

    monkeypatch.setattr(main, "whatsapp_download_media", should_not_download)

    with pytest.raises(ToolError, match="Input should be a valid integer"):
        await main.mcp.call_tool(
            "view_media",
            {"message_id": "message-1", "chat_jid": "chat@g.us", "max_dimension": max_dimension},
        )

    assert download_calls == 0


def test_view_media_shows_a_pdf_page_and_says_which(tmp_path, monkeypatch):
    source = tmp_path / "document_1.pdf"
    source.write_bytes(b"%PDF-1.3\n")
    monkeypatch.setattr(main, "whatsapp_download_media", lambda *_args: str(source))
    calls = []

    def fake_render(path, page, max_dimension, work_dir):
        calls.append((path, page, max_dimension))
        return b"jpeg-bytes", 7, 7

    monkeypatch.setattr(media_preview, "render_pdf_page", fake_render)

    caption, image = main.view_media("message-1", "chat@g.us", max_dimension=1600, page=-1)

    assert calls == [(str(source), -1, 1600)]
    assert caption == "Page 7 of 7 of this PDF."
    assert base64.b64decode(image.to_image_content().data) == b"jpeg-bytes"
    assert image.to_image_content().mimeType == "image/jpeg"


def test_view_media_reports_a_page_the_pdf_does_not_have(tmp_path, monkeypatch):
    source = tmp_path / "document_1.pdf"
    source.write_bytes(b"%PDF-1.3\n")
    monkeypatch.setattr(main, "whatsapp_download_media", lambda *_args: str(source))
    monkeypatch.setattr(media_preview, "pdf_tools_available", lambda: True)
    monkeypatch.setattr(media_preview, "pdf_page_count", lambda _path: 2)

    result = main.view_media("message-1", "chat@g.us", page=5)

    assert result == {
        "success": False,
        "message": "This PDF has 2 pages: ask for page 1 to 2, or -1 for the last",
        "file_path": str(source),
    }


def test_view_media_ignores_page_for_a_photo(tmp_path, monkeypatch):
    source = tmp_path / "photo.jpg"
    source.write_bytes(b"\xff\xd8\xff\xe0jpeg")
    monkeypatch.setattr(main, "whatsapp_download_media", lambda *_args: str(source))
    monkeypatch.setattr(media_preview, "render_preview", lambda *_args, **_kwargs: (b"image-bytes", "jpeg"))

    image = main.view_media("message-1", "chat@g.us", page=3)

    assert base64.b64decode(image.to_image_content().data) == b"image-bytes"


async def test_view_media_mcp_returns_the_page_line_then_the_image(tmp_path, monkeypatch):
    source = tmp_path / "document_1.pdf"
    source.write_bytes(b"%PDF-1.3\n")
    monkeypatch.setattr(main, "whatsapp_download_media", lambda *_args: str(source))
    monkeypatch.setattr(media_preview, "render_pdf_page", lambda *_args, **_kwargs: (b"jpeg-bytes", 1, 3))

    result = await main.mcp.call_tool("view_media", {"message_id": "message-1", "chat_jid": "chat@g.us", "page": 1})
    contents = result[0] if isinstance(result, tuple) else result

    assert [content.type for content in contents] == ["text", "image"]
    assert contents[0].text == "Page 1 of 3 of this PDF."
    assert contents[1].mimeType == "image/jpeg"


@pytest.mark.parametrize("page", ["2", 1.5, True])
async def test_view_media_mcp_rejects_coerced_pages_before_download(monkeypatch, page):
    def should_not_download(*_args):
        raise AssertionError("invalid MCP input must not download media")

    monkeypatch.setattr(main, "whatsapp_download_media", should_not_download)

    with pytest.raises(ToolError, match="Input should be a valid integer"):
        await main.mcp.call_tool("view_media", {"message_id": "message-1", "chat_jid": "chat@g.us", "page": page})
