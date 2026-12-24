import { useEffect, useRef } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import brand from "../../../internal/brand/brand.json";
import type { TextId } from "../texts/texts";

let isFirst = true;

/** The heading of a page. When a page opens, the browser's tab gets its name, and the
 * keyboard and a screen reader continue here. `tab` is for a heading that changes. */
export function Title({ id, tab = id }: { id: TextId; tab?: TextId }) {
  const intl = useIntl();
  const heading = useRef<HTMLHeadingElement>(null);
  const name = `${intl.formatMessage({ id: tab })} · ${brand.name}`;

  useEffect(() => {
    document.title = name;
  }, [name]);

  useEffect(() => {
    // The browser itself decides where the first page begins. And when somebody
    // has opened the search meanwhile, they are typing there.
    if (!isFirst && !document.querySelector("[role=dialog]"))
      heading.current?.focus({ preventScroll: true });
    isFirst = false;
  }, []);

  return (
    <h1 ref={heading} tabIndex={-1} className="outline-0">
      <FormattedMessage id={id} />
    </h1>
  );
}

/** For a dialog whose button is gone when it closes. */
export const focusTitle = () => document.querySelector("h1");
