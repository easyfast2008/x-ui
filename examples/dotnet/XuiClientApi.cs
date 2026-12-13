#nullable enable
using System;
using System.Collections.Generic;
using System.Net;
using System.Net.Http;
using System.Net.Http.Json;
using System.Text.Json;
using System.Text.Json.Serialization;
using System.Threading;
using System.Threading.Tasks;

// .NET 8. Use one instance per configured panel and admin identity.
// Keep credentials and client UUIDs out of URLs, logs and exception messages.
public sealed class XuiClientApi : IDisposable
{
    private readonly HttpClient _http;
    private static readonly JsonSerializerOptions Json = new()
    {
        PropertyNamingPolicy = JsonNamingPolicy.CamelCase,
        DefaultIgnoreCondition = JsonIgnoreCondition.WhenWritingNull
    };

    public XuiClientApi(Uri panel)
    {
        if (!panel.IsAbsoluteUri || panel.UserInfo.Length != 0 || panel.Query.Length != 0 ||
            panel.Fragment.Length != 0 || !panel.AbsolutePath.EndsWith("/", StringComparison.Ordinal) ||
            (panel.Scheme != "https" && !(panel.Scheme == "http" && panel.IsLoopback)))
            throw new ArgumentException("Supply an HTTPS panel base URL including a trailing slash.");
        _http = new HttpClient(new HttpClientHandler
        {
            AllowAutoRedirect = false,
            CookieContainer = new CookieContainer(),
            UseCookies = true
        }) { BaseAddress = panel, Timeout = TimeSpan.FromSeconds(15) };
    }

    public sealed class PanelException(HttpStatusCode status, string code)
        : Exception($"Panel returned {(int)status} ({code})")
    {
        public HttpStatusCode Status { get; } = status;
        public string Code { get; } = code;
    }

    public sealed class Command
    {
        public required Guid Id { get; init; }
        public required string Email { get; init; }
        public Guid? RequestId { get; init; }
        public string? ExpectedVersion { get; init; }
        public long? TotalGB { get; init; } // Absolute bytes
        public long? ExpiryTime { get; init; } // UTC Unix milliseconds
        public int? LimitIp { get; init; }
        public bool? ResetTraffic { get; init; }
    }

    public sealed record TrafficRow(int Id, int InboundId, string Email, bool Enable, bool Suspended, bool Archived,
                                    long Up, long Down, long Total, long ExpiryTime);
    public sealed record Snapshot(string Operation, Guid? RequestId, long At, string Version,
                                  bool Replayed, string Runtime, bool InboundEnabled, int LimitIp,
                                  TrafficRow Traffic, string Reason, string[]? ActiveIps, Snapshot[]? History);

    public async Task LoginAsync(string username, string password, CancellationToken token = default)
    {
        using var form = new FormUrlEncodedContent(new Dictionary<string, string>
            { ["username"] = username, ["password"] = password });
        using var response = await _http.PostAsync("login", form, token);
        await ReadEnvelopeAsync(response, token);
    }

    public async Task<bool> SupportsClientsAsync(CancellationToken token = default)
    {
        using var response = await _http.GetAsync("xui/API/v1/capabilities", token);
        if (response.StatusCode == HttpStatusCode.NotFound) return false;
        var caps = await ReadEnvelopeAsync(response, token);
        if (caps.GetProperty("version").GetInt32() != 1 ||
            !caps.TryGetProperty("revision", out var revision) || revision.GetInt32() != 3) return false;
        var actions = new HashSet<string>(StringComparer.Ordinal);
        foreach (var value in caps.GetProperty("clientActions").EnumerateArray())
            if (value.GetString() is string name) actions.Add(name);
        return actions.IsSupersetOf(new[] { "lookup", "create", "renew", "operation",
                                          "disable", "enable", "update", "reset-traffic",
                                          "delete", "restore", "disconnect", "sessions", "history" });
    }

    public async Task<Snapshot> SendAsync(int inboundId, string action, Command command,
                                          CancellationToken token = default)
    {
        if (inboundId < 1 || command.Id == Guid.Empty || string.IsNullOrWhiteSpace(command.Email))
            throw new ArgumentException("Missing client identity.");
        if (action is not ("lookup" or "create" or "renew" or "operation" or
                           "disable" or "enable" or "update" or "reset-traffic" or
                           "delete" or "restore" or "disconnect" or "sessions" or "history"))
            throw new ArgumentException("Unsupported action.");
        if (action is not ("lookup" or "sessions" or "history") && command.RequestId.GetValueOrDefault() == Guid.Empty)
            throw new ArgumentException("Supply a persisted request ID.");
        var route = FormattableString.Invariant($"xui/API/v1/inbounds/{inboundId}/clients/{action}");
        // ByteArrayContent provides a fixed Content-Length for older reverse proxies.
        using var body = new ByteArrayContent(JsonSerializer.SerializeToUtf8Bytes(command, Json));
        body.Headers.ContentType = new System.Net.Http.Headers.MediaTypeHeaderValue("application/json");
        using var response = await _http.PostAsync(route, body, token);
        var obj = await ReadEnvelopeAsync(response, token);
        var value = obj.Deserialize<Snapshot>(Json);
        if (value?.Traffic == null || value.Traffic.Id < 1 || value.Traffic.InboundId != inboundId ||
            value.Traffic.Email != command.Email || value.RequestId != command.RequestId ||
            (action != "operation" && value.Operation != action) || value.Version?.Length != 64)
            throw new JsonException("Unconfirmed client response. Reconcile using the original request ID.");
        return value;
    }

    private static async Task<JsonElement> ReadEnvelopeAsync(HttpResponseMessage response, CancellationToken token)
    {
        if (response.Content.Headers.ContentType?.MediaType != "application/json")
            throw new HttpRequestException("Expected a JSON response. Check the panel URL and session.");
        var body = await response.Content.ReadFromJsonAsync<JsonElement>(Json, token);
        if (!response.IsSuccessStatusCode || !body.GetProperty("success").GetBoolean())
            throw new PanelException(response.StatusCode,
                body.TryGetProperty("code", out var error) ? error.GetString() ?? "unknown" : "rejected");
        return body.GetProperty("obj");
    }

    public void Dispose() => _http.Dispose();
}
