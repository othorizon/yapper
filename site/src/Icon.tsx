// The six Yapper icons used in the story, in a 24 × 24 viewBox.
const icons = {
  waveform: <path d="M3.5 10.5l0 3m4.25-6.5l0 10m4.25-13.5l0 17m4.25-12.5l0 8m4.25-5.5l0 3" />,
  check: <path d="M4.8 12.6l4.8 4.7l9.6-10.1" />,
  send: (
    <>
      <path d="M20.5 3.5l-16.9 6.1c-.22.1-.36.31-.36.55c0 .24.14.45.36.55l6.9 2.8l2.8 6.9c.1.22.31.36.55.36c.24 0 .45-.14.55-.36z" />
      <path d="M20.5 3.5l-10 10" />
    </>
  ),
  warning: (
    <>
      <path d="M10.3 4.3c.36-.59 1.01-.95 1.7-.95c.69 0 1.34.36 1.7.95l7.6 13.2c.35.61.36 1.37.01 1.99c-.35.61-1 1-1.71 1.01l-15.2 0c-.71-.01-1.36-.4-1.71-1.01c-.35-.62-.34-1.38.01-1.99z" />
      <path d="M12 9.5l0 4.3" />
      <path
        d="M13.1 17c0 .61-.49 1.1-1.1 1.1c-.61 0-1.1-.49-1.1-1.1c0-.61.49-1.1 1.1-1.1c.61 0 1.1.49 1.1 1.1z"
        fill="currentColor"
        stroke="none"
      />
    </>
  ),
  lightbulb: (
    <>
      <path d="M9.5 17.25l0-1.1c0-1-.55-1.75-1.3-2.45c-1.8-1.58-2.42-4.11-1.58-6.35c.85-2.23 2.99-3.72 5.38-3.72c2.39 0 4.53 1.49 5.38 3.72c.84 2.24.22 4.77-1.58 6.35c-.75.7-1.3 1.45-1.3 2.45l0 1.1z" />
      <path d="M10 20.25l4 0" />
      <path d="M12 6.4c1.71 0 3.1 1.39 3.1 3.1" />
    </>
  ),
  bell: (
    <>
      <path d="M6 9c0-3.31 2.69-6 6-6c3.31 0 6 2.69 6 6c0 4.5 1.4 6 2.7 7.3c.28.29.36.71.21 1.08c-.15.37-.51.61-.91.62l-16 0c-.4-.01-.76-.25-.91-.62c-.15-.37-.07-.79.21-1.08c1.3-1.3 2.7-2.8 2.7-7.3z" />
      <path d="M10.3 21c.36.59 1.01.95 1.7.95c.69 0 1.34-.36 1.7-.95" />
    </>
  ),
}

export function Icon({ name, size }: { name: keyof typeof icons; size?: number }) {
  return (
    <svg
      className="ico"
      aria-hidden="true"
      viewBox="0 0 24 24"
      width={size}
      height={size}
      fill="none"
      stroke="currentColor"
      strokeWidth={1.75}
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      {icons[name]}
    </svg>
  )
}
