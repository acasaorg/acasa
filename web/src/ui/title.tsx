import { type ReactNode, useEffect, useRef } from "react";
import { useIntl } from "react-intl";

import brand from "../../../internal/brand/brand.json";
import type { TextId } from "../texts/texts";

let isFirst = true;

type Props = {
  id: TextId;
  /** For a heading that isn't in the texts, like the name of the server. */
  children?: ReactNode;
  /** Inside a page that has its own heading. */
  isSecond?: boolean;
};

/** The heading of a page. When a page opens, the browser's tab gets its name, and the
 * keyboard and a screen reader continue here. */
export function Title({ id, children, isSecond = false }: Props) {
  const intl = useIntl();
  const heading = useRef<HTMLHeadingElement>(null);
  const name = `${intl.formatMessage({ id })} · ${brand.name}`;

  useEffect(() => {
    document.title = name;
  }, [name]);

  useEffect(() => {
    // The browser itself decides where the first page begins. And when somebody
    // has opened the search meanwhile, they are typing there.
    if (!isFirst && !document.querySelector("dialog[open]"))
      heading.current?.focus({ preventScroll: true });
    isFirst = false;
  }, []);

  const Heading = isSecond ? "h2" : "h1";
  return (
    <Heading ref={heading} tabIndex={-1} data-title className="outline-0">
      {children ?? intl.formatMessage({ id })}
    </Heading>
  );
}

/** For a dialog whose button is gone when it closes. */
export const focusTitle = () =>
  [...document.querySelectorAll<HTMLElement>("[data-title]")].at(-1) ?? null;
