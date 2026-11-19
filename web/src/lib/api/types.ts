// Short names for the schemas of the OpenAPI contract (generated in ./schema.d.ts by
// `npm run gen:api`). Nothing here is written by hand except the aliases.

import type { components } from "./schema";

type S = components["schemas"];

export type ApiErrorBody = S["Error"];
export type AppConfig = S["AppConfig"];
export type Locale = S["Locale"];
export type Bundle = S["Bundle"];
export type Tokens = S["Tokens"];
export type Session = S["Session"];
export type User = S["User"];
export type Me = S["Me"];
export type Membership = S["Membership"];
export type DiagnosisQuota = S["DiagnosisQuota"];
export type PointsPage = S["PointsPage"];
export type PointsEntry = S["PointsEntry"];
export type Device = S["Device"];
export type BindResult = S["BindResult"];
export type Plant = S["Plant"];
export type Species = S["Species"];
export type Band = S["Band"];
export type Reading = S["Reading"];
export type ReadingInput = S["ReadingInput"];
export type ReadingsUpload = S["ReadingsUpload"];
export type ReadingsUploadResult = S["ReadingsUploadResult"];
export type History = S["History"];
export type HistoryBucket = S["HistoryBucket"];
export type HistoryStats = S["HistoryStats"];
export type Home = S["Home"];
export type Mood = S["Mood"];
export type MetricStatus = S["MetricStatus"];
export type Diagnosis = S["Diagnosis"];
export type DiagnosisSummary = S["DiagnosisSummary"];
export type DiagnosisDimension = S["DiagnosisDimension"];
export type TemperatureUnit = S["TemperatureUnit"];
