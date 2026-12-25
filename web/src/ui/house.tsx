import { useIntl } from "react-intl";

type Look = "fine" | "problem" | "dark";

const walls: Record<Look, string> = { fine: "#8d8d8d", problem: "#d94f4f", dark: "#6e6e6e" };

function Window({ x, y, lit }: { x: number; y: number; lit: boolean }) {
  return (
    <g transform={`translate(${x} ${y})`}>
      <path d="M-5-5h62v84h-62z" fill="#fff" />
      <path
        d="M0 0h52v74H0z"
        fill={lit ? "#f8b5cb" : "#a2a2a2"}
        className="transition-[fill] duration-500"
      />
      {lit && <path d="M0 0h52v14H0z" fill="#d98aa5" opacity=".45" />}
      <path d="M26 0v74M0 34h52" stroke="#fff" strokeWidth="5" />
      <path d="M-9 79h70v7h-70z" fill="#a2a2a2" />
    </g>
  );
}

function Flowers({ x }: { x: number }) {
  return (
    <g transform={`translate(${x} 0)`}>
      <path d="M0 263h62v11H0z" fill="#303030" />
      <g fill="#f8b5cb">
        <circle cx="8" cy="257" r="7" />
        <circle cx="22" cy="252" r="8" />
        <circle cx="38" cy="255" r="8" />
        <circle cx="53" cy="257" r="7" />
      </g>
    </g>
  );
}

/** The server as a house: its windows are lit while it answers. */
export function House({ look }: { look: Look }) {
  const intl = useIntl();
  const lit = look !== "dark";
  return (
    <svg
      viewBox="0 0 520 400"
      role="img"
      aria-label={intl.formatMessage({ id: lit ? "houseLabel" : "houseDarkLabel" })}
      className="block w-full"
    >
      <circle cx="440" cy="70" r="34" fill="#fff" opacity=".9" />
      <path d="M0 340c90-60 170-40 260-20s180 0 260-30v110H0z" fill="#1f1f1f" opacity=".45" />
      <path d="M60 150h400v250H60z" fill={walls[look]} />
      <path d="M330 150h130v250H330z" fill="#303030" opacity=".24" />
      <path d="M60 150h400v20H60z" fill="#303030" opacity=".28" />
      <path d="M30 156 104 46h312l74 110z" fill="#636363" />
      <path d="M330 46h86l74 110H360z" fill="#474747" />
      <path d="M30 150h460v12H30z" fill="#fff" />
      <path d="M350 24h34v62h-34z" fill="#fff" />
      <path d="M344 18h46v12h-46z" fill="#a2a2a2" />
      {[92, 190, 288, 386].map((x) => (
        <Window key={x} x={x} y={182} lit={lit} />
      ))}
      <Flowers x={87} />
      <Flowers x={283} />
      <Window x={92} y={296} lit={lit} />
      <Window x={386} y={296} lit={lit} />
      <path d="M206 290h108v110H206z" fill="#fff" />
      <path d="M214 298h92v102h-92z" fill="#303030" />
      <path
        d="M226 312h30v34h-30zM264 312h30v34h-30z"
        fill={lit ? "#f8b5cb" : "#a2a2a2"}
        className="transition-[fill] duration-500"
      />
      <circle cx="294" cy="362" r="5" fill="#f8b5cb" />
    </svg>
  );
}
