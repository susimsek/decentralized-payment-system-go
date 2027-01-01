## Introduction

The Payment API creates and tracks non-custodial native-asset payments on a configured EVM network. It uses versioned `/v1` resource URLs, JSON request and response bodies, and standard HTTP methods and status codes. Amounts are decimal strings in wei. The OpenAPI document describes each operation and its response fields.

Register a treasury, create a payment intent, and have the payer sign and broadcast the transfer with their wallet. The API verifies and tracks the payment; it does not hold wallet private keys or sign transactions. Test and live data are isolated by account and mode.

Use the operation reference to inspect parameters, responses, and examples. **Test Request** sends a real request to the selected API instance.

    curl 'http://localhost:8080/v1/payments/<PAYMENT_ID>' \
      -H 'Authorization: Bearer <API_KEY>'

## Authentication

Authenticate merchant requests with an account-scoped API key in the `Authorization` header. The key selects the account and test or live mode.

    Authorization: Bearer <API_KEY>

Secret keys can manage account keys. Restricted keys have only their assigned permissions. Store keys securely on the server and use the narrowest permissions needed. A newly issued key secret is shown only once.

Operator endpoints require an RFC 9421 HTTP message signature using `Signature`, `Signature-Input`, and `Content-Digest`; a merchant API key is not sufficient. Sign each retry with a fresh signature.

**Try a request**

1. Select an operation in the sidebar and choose **Test Request**.
2. In **Authentication**, select `bearerAuth` and enter the API key as the Bearer Token, without the `Bearer` prefix.
3. Fill in required path parameters, headers, and request body fields, then choose **Send Request**. Inspect the status, response headers, and body in the response panel.

Requests run against the selected API instance and can change its data. Use a test-mode key for test requests. The reference does not persist authentication across page reloads.

## Errors

The API returns RFC 9457 Problem Details with the `application/problem+json` media type. Use the HTTP status and stable `code` to handle errors; `title` and `detail` provide human-readable messages. Validation errors can include field violations. Set `Accept-Language` to `en` or `tr` to select the message language.

**Error attributes**

| Attribute | Description |
| --- | --- |
| `type` | URI identifying the problem type; this API uses `about:blank`. |
| `title` | Short, localized summary of the problem. |
| `status` | HTTP status code for the problem. |
| `detail` | Localized explanation of the error. |
| `code` | Stable application error code for programmatic handling. |
| `timestamp` | UTC time the problem was generated, in RFC 3339 format. |
| `violations` | Optional list of field validation errors. Each item contains `field`, `code`, and localized `message`. |

Use the HTTP status and `code` for application logic. Use the localized text for display rather than matching it in code.

**Violation attributes**

When field validation fails, each entry in `violations` describes one invalid field or parameter.

| Attribute | Description |
| --- | --- |
| `field` | Name of the invalid request field or parameter. |
| `code` | Stable validation code, such as `AMOUNT_TOO_SMALL` or `INVALID_VALUE`. |
| `message` | Localized explanation suitable for display. |

**HTTP status codes**

| Status | Meaning |
| --- | --- |
| 400 | The request is malformed or a business rule rejected it. |
| 401 | Authentication failed. |
| 403 | Access is denied. |
| 404 | The resource or route was not found. |
| 409 | An idempotent request is already in progress. |
| 422 | A field or path parameter failed validation. |
| 429 | The request limit was exceeded. |
| 500 | An unexpected server error occurred. |
| 503 | The service or a required dependency is temporarily unavailable. |

**Error codes**

The `code` attribute identifies the failure. The response for each operation lists applicable errors. Executed business errors can be replayed for the same idempotency key; review the result before starting a new attempt.

| HTTP status | Code | Meaning and action |
| --- | --- | --- |
| 400 | `BAD_REQUEST` | Malformed request or an invalid operation. Correct the request. |
| 400 | `API_KEY_INACTIVE` | The key has been revoked or rotated and cannot be rotated again. |
| 400 | `CHAIN_FROZEN` | The chain is frozen; wait for the operator to resolve it. |
| 400 | `IDEMPOTENCY_KEY_REUSED` | The key belongs to a different request. Use a new key for a new operation. |
| 400 | `LAST_API_KEY` | The last non-expiring secret key cannot be revoked. Create another eligible key first. |
| 400 | `PAYMENT_EXPIRED` | The payment expired before the transaction was attached. |
| 400 | `PAYMENT_UNEXPECTED_STATE` | The payment state does not allow the operation. Retrieve the payment before proceeding. |
| 400 | `TRANSACTION_ALREADY_USED` | The transaction is already associated with another payment. |
| 400 | `TRANSACTION_NOT_FOUND` | The transaction was not visible on the chain. Check its status before a new attempt. |
| 400 | `TREASURY_NOT_SET` | No active treasury is configured for the account and mode. |
| 400 | `TREASURY_DESTINATION_MISMATCH` | The payment recipient differs from the active treasury. |
| 400 | `TREASURY_CHALLENGE_INVALID` | The treasury challenge or its input is invalid. |
| 400 | `TREASURY_CHALLENGE_EXPIRED` | The treasury challenge expired. Create a new challenge. |
| 400 | `TREASURY_CHALLENGE_USED` | The treasury challenge was already used. Create a new challenge. |
| 400 | `TREASURY_PROOF_INVALID` | The treasury ownership proof is invalid. |
| 400 | `TREASURY_CHANGE_PENDING` | A treasury change is already pending. |
| 400 | `TREASURY_UNCHANGED` | The proposed treasury is already active. |
| 400 | `TREASURY_UNEXPECTED_STATE` | The treasury state does not allow the operation. |
| 401 | `API_KEY_MISSING` | Supply an account API key in the Authorization header. |
| 401 | `API_KEY_INVALID` | Supply a valid account API key. |
| 401 | `API_KEY_EXPIRED` | Supply an unexpired account API key. |
| 401 | `SIGNATURE_INVALID` | The operator request signature is invalid. Check the signed request. |
| 401 | `SIGNATURE_REPLAYED` | The operator signature was already used. Sign the request again. |
| 401 | `UNAUTHORIZED` | Authentication failed. Check the credentials. |
| 402 | `PAYMENT_REQUIRED` | Payment is required for the request. |
| 403 | `PERMISSION_DENIED` | The API key does not have the required permission. |
| 403 | `TESTMODE_CHARGES_ONLY` | Live access is not enabled for the account. |
| 403 | `FORBIDDEN` | The operation is not permitted. |
| 404 | `NOT_FOUND` | The resource or route was not found. Account-scoped resources outside the current account or mode are also treated as not found. |
| 405 | `METHOD_NOT_ALLOWED` | The HTTP method is not supported for the request. |
| 406 | `NOT_ACCEPTABLE` | The requested response media type is not available. |
| 408 | `REQUEST_TIMEOUT` | The request timed out. |
| 409 | `IDEMPOTENCY_KEY_IN_USE` | The request is in progress or its claim was lost. Retry the same request with the same key. |
| 409 | `CONFLICT` | The request conflicts with the current state. |
| 413 | `CONTENT_TOO_LARGE` | The request body exceeds an applicable limit. |
| 415 | `UNSUPPORTED_MEDIA_TYPE` | The request media type is not supported. |
| 422 | `VALIDATION_ERROR` | A field or parameter is invalid. Inspect `violations`. |
| 429 | `RATE_LIMIT` | The request limit was reached. Wait for `Retry-After`. |
| 429 | `TOO_MANY_REQUESTS` | Too many requests. Wait before retrying. |
| 500 | `INTERNAL_ERROR` | An unexpected error occurred. Record `Request-Id` for investigation. |
| 503 | `SERVICE_UNAVAILABLE` | The service or a dependency is temporarily unavailable. Wait for `Retry-After`. |
| 503 | `CHAIN_UNAVAILABLE` | The chain provider is temporarily unavailable. Wait for `Retry-After`. |
| 504 | `GATEWAY_TIMEOUT` | An upstream operation timed out. |

Other application HTTP errors use `HTTP_<status>` when no specific mapping exists.

**Violation codes**

These values appear in `violations[].code`, alongside the affected `field` and localized `message`.

| Code | Meaning and action |
| --- | --- |
| `REQUIRED` | A required field or parameter is missing. Provide it. |
| `EMPTY` | A value must not be empty. Provide a non-empty value. |
| `INVALID_VALUE` | A field or parameter has an invalid value or format. Correct it. |
| `AMOUNT_TOO_SMALL` | `amountWei` is below 1 wei. Increase it. |
| `AMOUNT_TOO_LARGE` | `amountWei` exceeds the uint256 maximum. Decrease it. |

A 429 or application-generated 503 includes `Retry-After` in seconds. Wait at least that long before retrying and use an appropriate backoff. When retrying a write, retain its idempotency key.

    {
      "type": "about:blank",
      "title": "Unprocessable Content",
      "status": 422,
      "detail": "One or more fields failed validation.",
      "code": "VALIDATION_ERROR",
      "timestamp": "2026-12-10T18:30:00Z",
      "violations": [
        {
          "field": "amountWei",
          "code": "AMOUNT_TOO_SMALL",
          "message": "Amount must be at least 1 wei."
        }
      ]
    }

## Idempotent requests

Use an `Idempotency-Key` to safely retry supported POST requests without repeating an operation. Generate a unique key for each new attempt; keep the same key, method, target, and body for a retry. Keys contain up to 255 printable ASCII characters and are scoped to the authenticated account and mode. Avoid including sensitive information.

    Idempotency-Key: payment-attempt-123

The first executed response, including a business error, is retained for 24 hours. A matching retry returns it with `Idempotent-Replayed: true`; use GET to retrieve the current payment state. After 24 hours, a reused key can execute a new request.

A different request using the same key returns 400 `IDEMPOTENCY_KEY_REUSED`. A request still in progress returns 409 `IDEMPOTENCY_KEY_IN_USE`. Authentication, authorization, malformed input, validation, rate limits, and temporary unavailability are not retained. Transaction hints ignore this header. Replayed API-key creation and rotation responses omit the secret.

## Pagination

API key and treasury lists use cursor pagination. Set `limit` from 1 to 100 (default 20), and pass an object ID as either `starting_after` or `ending_before`, but not both. The response includes `hasMore` to indicate whether another page is available.

Payment deposit lists use zero-based `page` and `size` parameters instead. The default size is 20 and the maximum is 100. List responses contain a `data` array and `hasMore`; deposit lists also return `page` and `size`.

    GET /v1/api_keys?limit=20&starting_after=<KEY_ID>
    GET /v1/payments/<PAYMENT_ID>/deposits?page=0&size=20

## Request IDs

Every response includes a server-generated `Request-Id`. Record it with the HTTP status and error code when investigating a failure; it can help locate the related logs and traces. Each request, including an idempotent retry, receives its own ID.

    Request-Id: req_12345678-1234-1234-1234-123456789abc

## Versioning

The API version is part of the resource path. The operations in this reference use `/v1`; the OpenAPI document version identifies the published description and does not select a different API version for a request.

    GET /v1/payments/<PAYMENT_ID>

## Enums

Fields with a fixed set of values list those values in their OpenAPI schemas. For example, a payment `status` can be `pending`, `submitted`, `confirmed`, `failed`, `reorged`, or `expired`. Read the operation and field descriptions for the meaning of each state.

    { "status": "pending" }

## Payment lifecycle

Create an intent for the active treasury using `payerAddress`, `recipientAddress`, and `amountWei`. The response includes `expiresAt`. Without discovery, the payer sends the transfer to `recipientAddress` and the client attaches its transaction hash before expiry. Broadcasting alone does not confirm a payment.

When discovery is configured, send the transfer to the returned `depositAddress` instead. An optional transaction hint prioritizes scanning; it does not bind a transaction or confirm a payment. Poll the payment to follow its status. The reconciler checks finalized chain data with both configured providers.

For discovery payments, `confirmed` means the deposit was finalized at the isolated address; it does not mean funds reached the treasury. Forwarding requires a separate external flush transaction. The API does not sign, broadcast, or track that flush.

    GET /v1/payments/<PAYMENT_ID>
    GET /v1/payments/<PAYMENT_ID>/deposits?page=0&size=20
