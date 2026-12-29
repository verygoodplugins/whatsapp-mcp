"""Check the descriptions clients actually receive from FastMCP."""

from main import mcp


async def test_tool_descriptions_are_concise():
    tools = await mcp.list_tools()
    assert tools
    for tool in tools:
        description = tool.description or ""
        assert description.strip(), f"{tool.name} needs a description"
        # A dependency-free size check. Keep examples and field lists in the README.
        assert len(description) <= 400, f"{tool.name} has {len(description)} characters (max 400)"
