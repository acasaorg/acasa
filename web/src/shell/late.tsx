import { type ComponentType, lazy, Suspense, useEffect, useState } from "react";

import { Waiting } from "./waiting";

/**
 * A component whose code comes when it is needed, with only the wall until then.
 * After a fallback of Suspense, React holds the content back for up to 300 ms,
 * also when it is there already. So Suspense is only for code that didn't come:
 * it asks once more, and then the page can say that it is broken.
 */
export function late<Props extends object>(
  load: () => Promise<{ default: ComponentType<Props> }>,
): ComponentType<Props> {
  const Lazy = lazy(load);
  let loaded: ComponentType<Props> | undefined;
  const now = () => loaded;

  return function Late(props: Props) {
    const [Code, setCode] = useState<ComponentType<Props> | undefined>(now);
    useEffect(() => {
      let isGone = false;
      const show = () => {
        if (!isGone) setCode(() => loaded ?? Lazy);
      };
      load().then((code) => {
        loaded = code.default;
        show();
      }, show);
      return () => {
        isGone = true;
      };
    }, []);
    if (!Code) return <Waiting />;
    return (
      <Suspense fallback={<Waiting />}>
        <Code {...props} />
      </Suspense>
    );
  };
}
