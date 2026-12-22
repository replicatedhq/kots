import { render } from "@testing-library/react";
import { Flex, Paragraph, Span } from "../common";

// styled-components v6 removed v5's unknown-prop filtering: styling-only props
// must be $-prefixed (transient) or they leak into the DOM as attributes.
// Props that v5 did forward (width, direction, size, color) stay unprefixed
// so the DOM output is unchanged from v5.
describe("shared styled components transient props", () => {
  it("keeps Flex styling-only props out of the DOM", () => {
    const { container } = render(
      <Flex
        $flex="1"
        $mt="30"
        $mb="20"
        $mr="20"
        $align="center"
        width="100%"
        direction="column"
      />
    );
    const el = container.firstChild as HTMLElement;
    expect(el.hasAttribute("flex")).toBe(false);
    expect(el.hasAttribute("mt")).toBe(false);
    expect(el.hasAttribute("mb")).toBe(false);
    expect(el.hasAttribute("mr")).toBe(false);
    expect(el.hasAttribute("align")).toBe(false);
  });

  it("keeps v5-forwarded props on Flex in the DOM", () => {
    const { container } = render(
      <Flex width="100%" direction="column" wrap="wrap" />
    );
    const el = container.firstChild as HTMLElement;
    expect(el.getAttribute("width")).toBe("100%");
    expect(el.getAttribute("direction")).toBe("column");
    expect(el.getAttribute("wrap")).toBe("wrap");
  });

  it("keeps Paragraph/Span weight transient while size and color forward", () => {
    const paragraph = render(<Paragraph size="16" $weight="bold" color="#ffffff" />);
    const paragraphEl = paragraph.container.firstChild as HTMLElement;
    expect(paragraphEl.hasAttribute("weight")).toBe(false);
    expect(paragraphEl.getAttribute("size")).toBe("16");
    expect(paragraphEl.getAttribute("color")).toBe("#ffffff");

    const span = render(<Span size="12" $weight="600" />);
    const spanEl = span.container.firstChild as HTMLElement;
    expect(spanEl.hasAttribute("weight")).toBe(false);
    expect(spanEl.getAttribute("size")).toBe("12");
  });
});
