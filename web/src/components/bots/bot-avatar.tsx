import { useState, type ReactNode } from "react";
import { resolveBotAvatar, type BotAvatarMascot } from "@/lib/bot-avatar";
import { cn } from "@/lib/utils";

export type BotAvatarSize = "xs" | "sm" | "md" | "lg";

const SIZE_CLASSES: Record<BotAvatarSize, string> = {
  xs: "size-[18px] rounded-[5px]",
  sm: "size-5 rounded-[5px]",
  md: "size-7 rounded-[7px]",
  lg: "size-[52px] rounded-[14px]",
};

const DETAIL_MODE: Record<BotAvatarSize, "hide" | "show"> = {
  xs: "hide",
  sm: "hide",
  md: "show",
  lg: "show",
};

function renderMascotArtwork(mascot: BotAvatarMascot): ReactNode {
  switch (mascot) {
    case "fox":
      return (
        <>
          <path d="M3.6 19 L3.4 3.2 Q3.5 1.4 5 2.5 L15.5 11 Z" fill="#e9773d" />
          <path d="M6 12.5 L5.9 6.2 L10.3 9.8 Z" fill="#8a3f22" />
          <g transform="matrix(-1 0 0 1 32 0)">
            <path d="M3.6 19 L3.4 3.2 Q3.5 1.4 5 2.5 L15.5 11 Z" fill="#e9773d" />
            <path d="M6 12.5 L5.9 6.2 L10.3 9.8 Z" fill="#8a3f22" />
          </g>
          <path d="M3 16.5 Q7.5 8.6 16 8.6 Q24.5 8.6 29 16.5 Q27 25 16 31 Q5 25 3 16.5 Z" fill="#e9773d" />
          <path d="M3 16.5 Q11 17 16 25 Q21 17 29 16.5 Q27 25 16 31 Q5 25 3 16.5 Z" fill="#fff6ec" />
          <ellipse cx="10.4" cy="17" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="11.1" cy="16.1" r="0.75" fill="#fff" />
          <ellipse cx="21.6" cy="17" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="22.3" cy="16.1" r="0.75" fill="#fff" />
          <ellipse cx="16" cy="28" rx="2.4" ry="1.8" fill="#2b2a33" />
        </>
      );
    case "cat":
      return (
        <>
          <path d="M4 17 L4.6 4.4 Q4.8 2.7 6.3 3.6 L15 9.5 Z" fill="#f0a94a" />
          <path d="M6.9 11.5 L7.2 7 L10.7 9.4 Z" fill="#f8cfc0" />
          <g transform="matrix(-1 0 0 1 32 0)">
            <path d="M4 17 L4.6 4.4 Q4.8 2.7 6.3 3.6 L15 9.5 Z" fill="#f0a94a" />
            <path d="M6.9 11.5 L7.2 7 L10.7 9.4 Z" fill="#f8cfc0" />
          </g>
          <ellipse cx="16" cy="20" rx="13" ry="10.8" fill="#f0a94a" />
          <path d="M16 10.4 v3.2 M11.9 11.2 l.5 2.5 M20.1 11.2 l-.5 2.5" fill="none" stroke="#b96d1b" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round" />
          <ellipse cx="10.4" cy="19.3" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="11.1" cy="18.4" r="0.75" fill="#fff" />
          <ellipse cx="21.6" cy="19.3" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="22.3" cy="18.4" r="0.75" fill="#fff" />
          <ellipse className="bot-avatar-detail" cx="6.8" cy="22.8" rx="2" ry="1.3" fill="#ef7f6c" opacity="0.75" />
          <ellipse className="bot-avatar-detail" cx="25.2" cy="22.8" rx="2" ry="1.3" fill="#ef7f6c" opacity="0.75" />
          <path d="M12.8 23.4 q1.6 1.9 3.2 0 q1.6 1.9 3.2 0" fill="none" stroke="#2b2a33" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" />
        </>
      );
    case "bear":
      return (
        <>
          <ellipse cx="6.8" cy="9.2" rx="4.9" ry="4.9" fill="#b07c53" />
          <ellipse cx="6.8" cy="9.2" rx="2.3" ry="2.3" fill="#dcb391" />
          <g transform="matrix(-1 0 0 1 32 0)">
            <ellipse cx="6.8" cy="9.2" rx="4.9" ry="4.9" fill="#b07c53" />
            <ellipse cx="6.8" cy="9.2" rx="2.3" ry="2.3" fill="#dcb391" />
          </g>
          <ellipse cx="16" cy="19.6" rx="12.6" ry="11.4" fill="#b07c53" />
          <ellipse cx="16" cy="23.4" rx="5.6" ry="4.4" fill="#f0d9c0" />
          <ellipse cx="10.5" cy="17.3" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="11.2" cy="16.4" r="0.75" fill="#fff" />
          <ellipse cx="21.5" cy="17.3" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="22.2" cy="16.4" r="0.75" fill="#fff" />
          <ellipse cx="16" cy="21.6" rx="2.3" ry="1.6" fill="#2b2a33" />
          <path d="M14.4 25 q1.6 1.3 3.2 0" fill="none" stroke="#2b2a33" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" />
        </>
      );
    case "rabbit":
      return (
        <>
          <g transform="rotate(-7 11 9)">
            <ellipse cx="10.8" cy="8.6" rx="3.7" ry="8.6" fill="#fffdf8" />
            <ellipse cx="10.8" cy="9" rx="1.6" ry="5.6" fill="#f5a9ad" />
          </g>
          <g transform="matrix(-1 0 0 1 32 0)">
            <g transform="rotate(-7 11 9)">
              <ellipse cx="10.8" cy="8.6" rx="3.7" ry="8.6" fill="#fffdf8" />
              <ellipse cx="10.8" cy="9" rx="1.6" ry="5.6" fill="#f5a9ad" />
            </g>
          </g>
          <ellipse cx="16" cy="21.8" rx="11.6" ry="9.8" fill="#fffdf8" />
          <ellipse cx="11.1" cy="20.6" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="11.8" cy="19.7" r="0.75" fill="#fff" />
          <ellipse cx="20.9" cy="20.6" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="21.6" cy="19.7" r="0.75" fill="#fff" />
          <ellipse className="bot-avatar-detail" cx="8" cy="24" rx="2" ry="1.3" fill="#f2918f" opacity="0.75" />
          <ellipse className="bot-avatar-detail" cx="24" cy="24" rx="2" ry="1.3" fill="#f2918f" opacity="0.75" />
          <ellipse cx="16" cy="23.3" rx="1.5" ry="1.1" fill="#ec7f88" />
          <path d="M14.3 25.4 q1.7 1.5 3.4 0" fill="none" stroke="#2b2a33" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" />
        </>
      );
    case "dog":
      return (
        <>
          <ellipse cx="16" cy="18.8" rx="11.2" ry="12" fill="#fff4e4" />
          <ellipse cx="21.4" cy="16.8" rx="4.3" ry="5" fill="#8f5f41" />
          <path d="M9.5 7.6 Q1.4 6.8 1.5 17.5 Q1.7 26 5.6 26 Q9.4 25.6 9.3 17.5 Q9.3 11.5 9.5 7.6 Z" fill="#8f5f41" />
          <g transform="matrix(-1 0 0 1 32 0)">
            <path d="M9.5 7.6 Q1.4 6.8 1.5 17.5 Q1.7 26 5.6 26 Q9.4 25.6 9.3 17.5 Q9.3 11.5 9.5 7.6 Z" fill="#8f5f41" />
          </g>
          <ellipse cx="10.9" cy="17.2" rx="2.1" ry="2.5" fill="#2b2a33" />
          <ellipse cx="21.1" cy="17.2" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="11.6" cy="16.3" r="0.75" fill="#fff" />
          <circle cx="21.8" cy="16.3" r="0.8" fill="#fff" />
          <ellipse cx="16" cy="21.3" rx="2.6" ry="1.9" fill="#2b2a33" />
          <path d="M14.2 24.4 h3.6 v2 a1.8 1.8 0 0 1 -3.6 0 Z" fill="#ef7f88" />
        </>
      );
    case "koala":
      return (
        <>
          <ellipse cx="5.9" cy="12" rx="5.9" ry="5.9" fill="#8291a5" />
          <ellipse cx="5.9" cy="12.2" rx="3" ry="3" fill="#f3c9cd" />
          <g transform="matrix(-1 0 0 1 32 0)">
            <ellipse cx="5.9" cy="12" rx="5.9" ry="5.9" fill="#8291a5" />
            <ellipse cx="5.9" cy="12.2" rx="3" ry="3" fill="#f3c9cd" />
          </g>
          <ellipse cx="16" cy="19" rx="11" ry="11.4" fill="#8291a5" />
          <ellipse cx="10.1" cy="17.4" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="10.8" cy="16.5" r="0.75" fill="#fff" />
          <ellipse cx="21.9" cy="17.4" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="22.6" cy="16.5" r="0.75" fill="#fff" />
          <ellipse cx="16" cy="20.6" rx="2.7" ry="3.7" fill="#353541" />
          <path d="M14 26.6 q2 1.4 4 0" fill="none" stroke="#353541" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" />
        </>
      );
    case "penguin":
      return (
        <>
          <path d="M3.6 34 V16.4 A12.4 12.6 0 0 1 28.4 16.4 V34 Z" fill="#5a86c6" />
          <path d="M16 13 Q12.6 9 8.9 12 Q5.6 15.8 7.4 21.6 Q9.6 29 16 29 Q22.4 29 24.6 21.6 Q26.4 15.8 23.1 12 Q19.4 9 16 13 Z" fill="#fdfefe" />
          <ellipse cx="11.2" cy="17.6" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="11.9" cy="16.7" r="0.75" fill="#fff" />
          <ellipse cx="20.8" cy="17.6" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="21.5" cy="16.7" r="0.75" fill="#fff" />
          <ellipse className="bot-avatar-detail" cx="9" cy="21.6" rx="2" ry="1.3" fill="#f2918f" opacity="0.75" />
          <ellipse className="bot-avatar-detail" cx="23" cy="21.6" rx="2" ry="1.3" fill="#f2918f" opacity="0.75" />
          <path d="M12.7 20.4 H19.3 Q20.2 20.4 19.6 21.2 L16.9 24.6 Q16 25.6 15.1 24.6 L12.4 21.2 Q11.8 20.4 12.7 20.4 Z" fill="#f59a35" />
        </>
      );
    case "duck":
      return (
        <>
          <path d="M15.6 8.5 Q15.8 4.6 12.9 3.4 M16.4 8.5 Q16.8 4.2 20 3.6" fill="none" stroke="#f7c52e" strokeWidth="3.2" strokeLinecap="round" strokeLinejoin="round" />
          <ellipse cx="16" cy="19" rx="12.2" ry="11.8" fill="#f7c52e" />
          <ellipse cx="10" cy="16.6" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="10.7" cy="15.7" r="0.75" fill="#fff" />
          <ellipse cx="22" cy="16.6" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="22.7" cy="15.7" r="0.75" fill="#fff" />
          <ellipse className="bot-avatar-detail" cx="7" cy="20.6" rx="2" ry="1.3" fill="#f08a4e" opacity="0.75" />
          <ellipse className="bot-avatar-detail" cx="25" cy="20.6" rx="2" ry="1.3" fill="#f08a4e" opacity="0.75" />
          <ellipse cx="16" cy="22.4" rx="7" ry="3.7" fill="#ef7d2d" />
          <path d="M10.9 22.3 Q16 24.4 21.1 22.3" fill="none" stroke="#a84a12" strokeWidth="1.3" strokeLinecap="round" strokeLinejoin="round" />
        </>
      );
    case "owl":
      return (
        <>
          <path d="M4 3.6 Q9.6 7.8 16 7.8 Q22.4 7.8 28 3.6 Q29.6 11 29.2 19.5 Q28.4 31 16 31 Q3.6 31 2.8 19.5 Q2.4 11 4 3.6 Z" fill="#8c70bd" />
          <ellipse cx="10" cy="16.6" rx="5.9" ry="5.9" fill="#fffaf0" />
          <ellipse cx="10.6" cy="16.8" rx="2.9" ry="2.9" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="11.6" cy="15.7" r="1" fill="#fff" />
          <g transform="matrix(-1 0 0 1 32 0)">
            <ellipse cx="10" cy="16.6" rx="5.9" ry="5.9" fill="#fffaf0" />
            <ellipse cx="10.6" cy="16.8" rx="2.9" ry="2.9" fill="#2b2a33" />
            <circle className="bot-avatar-detail" cx="11.6" cy="15.7" r="1" fill="#fff" />
          </g>
          <path d="M16 18.6 L18.7 21.6 L16 26 L13.3 21.6 Z" fill="#f59a35" />
        </>
      );
    case "frog":
      return (
        <>
          <ellipse cx="8.3" cy="8.8" rx="5.7" ry="5.7" fill="#62b369" />
          <g transform="matrix(-1 0 0 1 32 0)">
            <ellipse cx="8.3" cy="8.8" rx="5.7" ry="5.7" fill="#62b369" />
          </g>
          <ellipse cx="16" cy="20" rx="13.6" ry="10.8" fill="#62b369" />
          <ellipse cx="8.3" cy="8.7" rx="3.7" ry="3.7" fill="#fff" />
          <ellipse cx="8.8" cy="8.9" rx="2.1" ry="2.1" fill="#2b2a33" />
          <g transform="matrix(-1 0 0 1 32 0)">
            <ellipse cx="8.3" cy="8.7" rx="3.7" ry="3.7" fill="#fff" />
            <ellipse cx="8.8" cy="8.9" rx="2.1" ry="2.1" fill="#2b2a33" />
          </g>
          <path d="M8.6 20.6 Q16 27.4 23.4 20.6" fill="none" stroke="#1f5a31" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round" />
        </>
      );
    case "octopus":
      return (
        <>
          <path d="M7.6 21 Q7.4 27.6 3.6 28 M13 23 V29.4 M19 23 V29.4 M24.4 21 Q24.6 27.6 28.4 28" fill="none" stroke="#e8798f" strokeWidth="5" strokeLinecap="round" strokeLinejoin="round" />
          <ellipse cx="16" cy="14" rx="11.8" ry="11.6" fill="#e8798f" />
          <ellipse cx="11.2" cy="15.4" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="11.9" cy="14.5" r="0.75" fill="#fff" />
          <ellipse cx="20.8" cy="15.4" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="21.5" cy="14.5" r="0.75" fill="#fff" />
          <ellipse className="bot-avatar-detail" cx="7.8" cy="18.8" rx="2" ry="1.3" fill="#b93e5c" opacity="0.75" />
          <ellipse className="bot-avatar-detail" cx="24.2" cy="18.8" rx="2" ry="1.3" fill="#b93e5c" opacity="0.75" />
          <ellipse cx="16" cy="19.8" rx="1.6" ry="1.8" fill="#7d2440" />
        </>
      );
    case "ghost":
      return (
        <>
          <path d="M4.8 14.6 A11.2 11.8 0 0 1 27.2 14.6 V28.6 Q27.2 30.8 25.2 29.5 L22.4 27.6 L19.9 29.7 Q19.2 30.3 18.5 29.7 L16 27.6 L13.5 29.7 Q12.8 30.3 12.1 29.7 L9.6 27.6 L6.8 29.5 Q4.8 30.8 4.8 28.6 Z" fill="#f6f2ff" />
          <ellipse cx="11.9" cy="14.8" rx="2.1" ry="3.2" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="12.6" cy="13.9" r="0.75" fill="#fff" />
          <ellipse cx="20.1" cy="14.8" rx="2.1" ry="3.2" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="20.8" cy="13.9" r="0.75" fill="#fff" />
          <ellipse className="bot-avatar-detail" cx="8.7" cy="19" rx="2" ry="1.3" fill="#c9a4ee" opacity="0.75" />
          <ellipse className="bot-avatar-detail" cx="23.3" cy="19" rx="2" ry="1.3" fill="#c9a4ee" opacity="0.75" />
          <ellipse cx="16" cy="20.8" rx="1.7" ry="2.1" fill="#2b2a33" />
        </>
      );
    case "cloud":
      return (
        <>
          <path d="M8.2 27.6 A6.6 6.6 0 0 1 6.9 14.6 A9.4 9.4 0 0 1 24.4 12 A7.9 7.9 0 0 1 23.8 27.6 Z" fill="#fcfeff" />
          <ellipse cx="11.6" cy="18.4" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="12.3" cy="17.5" r="0.75" fill="#fff" />
          <ellipse cx="20.4" cy="18.4" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="21.1" cy="17.5" r="0.75" fill="#fff" />
          <ellipse className="bot-avatar-detail" cx="8" cy="21.8" rx="2" ry="1.3" fill="#8fbdf0" opacity="0.75" />
          <ellipse className="bot-avatar-detail" cx="24" cy="21.8" rx="2" ry="1.3" fill="#8fbdf0" opacity="0.75" />
          <path d="M13.8 22.2 q2.2 2.2 4.4 0" fill="none" stroke="#2b2a33" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" />
        </>
      );
    case "sun":
      return (
        <>
          <path d="M16 5.2 V2.9" transform="rotate(0 16 16)" stroke="#ee8a26" strokeWidth="4.6" strokeLinecap="round" />
          <path d="M16 5.2 V2.9" transform="rotate(45 16 16)" stroke="#ee8a26" strokeWidth="4.6" strokeLinecap="round" />
          <path d="M16 5.2 V2.9" transform="rotate(90 16 16)" stroke="#ee8a26" strokeWidth="4.6" strokeLinecap="round" />
          <path d="M16 5.2 V2.9" transform="rotate(135 16 16)" stroke="#ee8a26" strokeWidth="4.6" strokeLinecap="round" />
          <path d="M16 5.2 V2.9" transform="rotate(180 16 16)" stroke="#ee8a26" strokeWidth="4.6" strokeLinecap="round" />
          <path d="M16 5.2 V2.9" transform="rotate(225 16 16)" stroke="#ee8a26" strokeWidth="4.6" strokeLinecap="round" />
          <path d="M16 5.2 V2.9" transform="rotate(270 16 16)" stroke="#ee8a26" strokeWidth="4.6" strokeLinecap="round" />
          <path d="M16 5.2 V2.9" transform="rotate(315 16 16)" stroke="#ee8a26" strokeWidth="4.6" strokeLinecap="round" />
          <ellipse cx="16" cy="16" rx="10.2" ry="10.2" fill="#fdc43f" />
          <ellipse cx="12.1" cy="15.2" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="12.8" cy="14.3" r="0.75" fill="#fff" />
          <ellipse cx="19.9" cy="15.2" rx="2.1" ry="2.5" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="20.6" cy="14.3" r="0.75" fill="#fff" />
          <ellipse className="bot-avatar-detail" cx="9.1" cy="18.6" rx="2" ry="1.3" fill="#f08a4e" opacity="0.75" />
          <ellipse className="bot-avatar-detail" cx="22.9" cy="18.6" rx="2" ry="1.3" fill="#f08a4e" opacity="0.75" />
          <path d="M13.4 19 q2.6 2.8 5.2 0" fill="none" stroke="#2b2a33" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" />
        </>
      );
    case "mushroom":
      return (
        <>
          <path d="M7 17 H25 V23.4 Q25 31 16 31 Q7 31 7 23.4 Z" fill="#fff1dc" />
          <path d="M1.8 16.6 Q2.6 2.8 16 2.8 Q29.4 2.8 30.2 16.6 Q30.2 19.4 27.4 19.4 H4.6 Q1.8 19.4 1.8 16.6 Z" fill="#dc5a50" />
          <ellipse cx="9.2" cy="11.4" rx="2.9" ry="2.9" fill="#fff6ec" />
          <ellipse cx="19.8" cy="7.8" rx="2.4" ry="2.4" fill="#fff6ec" />
          <ellipse cx="24.6" cy="14.2" rx="2.1" ry="2.1" fill="#fff6ec" />
          <ellipse cx="12.1" cy="23.2" rx="1.9" ry="2.2" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="12.8" cy="22.3" r="0.75" fill="#fff" />
          <ellipse cx="19.9" cy="23.2" rx="1.9" ry="2.2" fill="#2b2a33" />
          <circle className="bot-avatar-detail" cx="20.6" cy="22.3" r="0.75" fill="#fff" />
          <path d="M14.6 26.6 q1.4 1.2 2.8 0" fill="none" stroke="#2b2a33" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" />
        </>
      );
    case "robot":
      return (
        <>
          <path d="M16 4 V8" fill="none" stroke="#44699a" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" />
          <ellipse cx="16" cy="3.6" rx="2.5" ry="2.5" fill="#f5a63a" />
          <rect x="1.4" y="14" width="5" height="8" rx="2.2" fill="#44699a" />
          <rect x="25.6" y="14" width="5" height="8" rx="2.2" fill="#44699a" />
          <rect x="4" y="7.4" width="24" height="22" rx="7" fill="#6c9ad2" />
          <rect x="7" y="11.4" width="18" height="13" rx="4.6" fill="#26303f" />
          <ellipse cx="12" cy="16.8" rx="1.9" ry="2.3" fill="#8ff0dc" />
          <ellipse cx="20" cy="16.8" rx="1.9" ry="2.3" fill="#8ff0dc" />
          <path d="M13.8 20.8 q2.2 1.7 4.4 0" fill="none" stroke="#8ff0dc" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
        </>
      );
  }
}

export interface BotAvatarProps {
  id?: string;
  avatar?: string;
  name?: string;
  size?: BotAvatarSize;
  disabled?: boolean;
  className?: string;
}

/** BotAvatar renders a flat geometric cartoon SVG preset or external image avatar for a Bot. */
export function BotAvatar({ id, avatar, name, size = "md", disabled = false, className }: BotAvatarProps) {
  const [failedSrc, setFailedSrc] = useState<string | null>(null);
  const trimmedName = (name ?? "").trim();
  const resolved = resolveBotAvatar({ id, avatar, name: trimmedName });
  const showImage = resolved.kind === "image" && failedSrc !== resolved.src;
  const preset = resolved.kind === "preset" ? resolved.preset : resolved.fallback;

  return (
    <span
      aria-hidden="true"
      data-bot-avatar={trimmedName || id?.trim() || ""}
      data-bot-avatar-preset={`${preset.mascot}/${preset.color}`}
      data-bot-avatar-bg={showImage ? undefined : preset.color}
      data-bot-avatar-detail={DETAIL_MODE[size]}
      className={cn(
        "inline-flex shrink-0 select-none items-center justify-center overflow-hidden",
        SIZE_CLASSES[size],
        disabled && "grayscale opacity-50",
        className,
      )}
    >
      {showImage ? (
        <img
          src={resolved.src}
          alt=""
          className="size-full object-cover"
          onError={() => setFailedSrc(resolved.src)}
        />
      ) : (
        <svg viewBox="0 0 32 32" className="block size-full" aria-hidden="true">
          {renderMascotArtwork(preset.mascot)}
        </svg>
      )}
    </span>
  );
}
