import type { Metadata } from "next";
import type { ReactNode } from "react";

import { AppRoot } from "@/components/AppRoot";

import "./globals.css";

export const metadata: Metadata = {
  title: "plantemoji simulator",
  description: "A stand-in for the iOS app and the hardware, for testing the plantemoji backend.",
};

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="en">
      <body>
        <AppRoot>{children}</AppRoot>
      </body>
    </html>
  );
}
