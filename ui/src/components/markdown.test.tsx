import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { Markdown } from "./markdown";

describe("<Markdown>", () => {
  it("renders headings, bold and fenced code as elements", () => {
    const html = renderToStaticMarkup(<Markdown src={"# Summary\n\nDid **a lot**.\n\n```sh\nmake test\n```"} />);
    expect(html).toContain("<h3>Summary</h3>");
    expect(html).toContain("<strong>a lot</strong>");
    expect(html).toContain("<pre>make test</pre>");
    expect(html).not.toContain("**");
    expect(html).not.toContain("```");
  });

  it("never lets text become markup", () => {
    const html = renderToStaticMarkup(<Markdown src={"<img src=x onerror=alert(1)> [x](javascript:alert(1))"} />);
    expect(html).not.toContain("<img");
    expect(html).not.toContain("javascript:");
  });
});
