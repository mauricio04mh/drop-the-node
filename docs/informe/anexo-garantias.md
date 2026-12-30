# Informe, anexo: todas las garantías

La lista completa de lo que promete la versión nativa, con la función que hace cumplir cada garantía. Las principales están explicadas en la [parte 1](1-servicio-y-arquitectura.md), sección 1. Entre paréntesis va la sección de [decisions.md](../decisions.md) o de [contract.md](../contract.md) que la declara. Las rutas son relativas a `native/`.

| Tipo | Qué significa |
|---|---|
| **Corrección** | Se cumple siempre que se cumplan los supuestos. |
| **Semántica** | Qué significa una respuesta o qué efecto tiene una operación, cuando podría entenderse de otra forma. |
| **Objetivo** | Se persigue y se mide, pero puede no alcanzarse. |
| **Límite** | Lo que el sistema no hace, dicho de antemano. |
| **Supuesto** | Lo que se da por cierto y, si falla, deja sin efecto lo demás. |

## Replicación y lectura

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G1 | Corrección | Con como mucho 2 almacenes caídos, todo objeto confirmado sigue legible y toda escritura puede guardar sus 3 réplicas. («Cuántas copias guardar…») | `Cluster.GetTraced` (`internal/cluster/read.go`) pide a otra réplica y baja por todo el orden de colocación; `Cluster.Put` (`internal/cluster/write.go`) sustituye a cada almacén que falla o vence su plazo por el siguiente del orden hasta tener `confirmed == replicas`. |
| G2 | Límite | Con 3 o más caídos, las subidas fallan y algunas pistas no se pueden reproducir: el sistema responde `Unavailable` y nunca entrega datos incorrectos. («Cuántas copias guardar…») | `Cluster.Put` devuelve `Unavailable` cuando no quedan almacenes donde escribir; `Cluster.GetTraced`, si no puede afirmar la ausencia; `Session.read` (`internal/playback/session.go`) termina con `Unavailable` tras `DTN_GIVE_UP_SECONDS`; `rpc.Conn.Get` (`internal/rpc/client.go`) rechaza los bytes cuyo hash no es el identificador. |
| G3 | Supuesto | Cada almacén está en su propio nodo, y los nodos no fallan a la vez salvo por un fallo de la máquina física que los aloja. («Cuántas copias guardar…») | Despliegue: `cluster.sh up` crea un contenedor por almacén, con su IP y su volumen. `Store.lock` impide que dos almacenes usen la misma carpeta. |
| G4 | Corrección | Todos los clientes calculan el mismo orden de colocación, y quien lo recorre entero encuentra cualquier réplica confirmada que siga viva. («En qué almacenes se coloca cada réplica») | `placement.Order` (`internal/placement/placement.go`): SHA-256 del nombre lógico y del identificador, sin estado. `GetTraced` no termina con `NotFound` mientras quede algún almacén del orden sin probar (`certain`). |
| G5 | Límite | Con muchas escrituras pequeñas a la vez y retraso de red, algunas superan su plazo aunque el almacén esté sano. Depende de `DTN_TIMEOUT_MIN_MS`, no de `DTN_MIN_WRITE_MBPS`. No se pierde nada: la réplica se escribe también en el siguiente almacén del orden. («Valores fijados con medidas») | `Cluster.writeTimeout` suma al plazo adaptativo (`Detector.Timeout`, como mínimo `DTN_TIMEOUT_MIN_MS`) el tiempo del tamaño a `DTN_MIN_WRITE_MBPS`; vencido, `Cluster.Put` escribe en el siguiente (`late`, `replace`) y la escritura lenta sigue contando si termina. |
| G6 | Corrección | El audio entregado al decodificador es idéntico byte a byte al guardado, o la reproducción termina con un error. Nunca se entrega un segmento corrupto ni se salta uno. («Qué hace el reproductor cuando una lectura falla») | `rpc.Conn.Get` comprueba el hash al llegar (`Corrupt`); `Session.feed` entrega los segmentos en orden y espera al siguiente; `Session.finish` comprueba que se entregaron todos los del manifiesto, en orden. |
| G7 | Objetivo | Con como mucho 2 almacenes caídos, la reproducción no tiene cortes, si el retraso de duplicación más una lectura de otra réplica caben en el audio del búfer. («Qué hace el reproductor cuando una lectura falla») | `Cluster.GetTraced` duplica tras `Detector.HedgeDelay` (`internal/detector/detector.go`); `Session.fetch` mantiene pedidos `DTN_BUFFER_SECONDS` por delante. Medido en [E3](../experiments/E3-pares-de-fallos.md): 0 cortes en los 15 pares de fallos. |
| G8 | Límite | Si ninguna réplica de un segmento responde durante `DTN_GIVE_UP_SECONDS`, la reproducción termina con `Unavailable`. | `Session.read`: reintenta con espera exponencial y variación aleatoria hasta `giveUp`. |
| G9 | Límite | Si un segmento no existe en ningún almacén, la reproducción termina enseguida con `NotFound`. | `Session.read`, caso `ClassNotFound`. |
| G10 | Semántica | Retirar una pista mientras suena no interrumpe la reproducción: termina normalmente. (contract.md, § 3.3) | Las lápidas solo se consultan antes de empezar, en `Client.openTrack`; la sesión (`internal/playback/session.go`) solo lee segmentos con `GetTraced` y nunca vuelve a mirarlas. |
| G11 | Corrección | El tiempo en pausa nunca cuenta como corte, y pausar no cambia el audio entregado. (contract.md, § 3.3) | `Session.Pause` marca la pausa y guarda el corte en curso (`stallCarry`); mientras dura, `Session.pull` entrega silencio sin avanzar la posición ni abrir cortes, y `Session.feed` sigue entregando los mismos segmentos en el mismo orden. La pausa se ofrece en el panel web; la orden `dtn play` no la tiene. |
| G12 | Límite | Una lectura que ya estaba fallando sigue contando `DTN_GIVE_UP_SECONDS` durante la pausa: la sesión puede terminar con `failed` en pausa. (contract.md, § 3.3) | `Session.read` cuenta su plazo (`giveUp`) con el reloj, sin mirar si la sesión está en pausa. |
| G13 | Corrección | Con como mucho 2 almacenes caídos, nunca se responde `NotFound` para una pista confirmada y no retirada. («Cuándo se responde «no existe» y cuándo «no disponible»») | `Cluster.GetTraced`: `NotFound` solo si se probó todo el orden y los que no dijeron «no lo tengo» son menos de N (`certain`). |
| G14 | Objetivo | Los intentos de un cliente no superan sus primeras peticiones en más de `DTN_RETRY_BUDGET` (0,2) más un mínimo de 10 cada 10 s, salvo los reintentos ya espaciados. («Qué hace un almacén cuando está al máximo de peticiones») | `budget` (`internal/cluster/budget.go`): `sent`, `spent` y `allows`; sin presupuesto, `GetTraced` y `Put` esperan `backoff` en vez de duplicar. Medido en [E4](../experiments/E4-carga-y-conflictos.md): con 256 lecturas para 40 plazas, 1,5–1,7 intentos por lectura; sin límite, 2,8–3,3. |

## Pertenencia, configuración y comunicación

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G15 | Corrección | Ningún proceso lee ni escribe con un S o un N distintos de los de los almacenes que le responden. («Cómo sabe cada cliente qué almacenes existen») | `rpc.Conn.Handshake` (al conectarse, desde `Cluster.handshake` y `checkOthers` en `cmd/dtn-store`); `server.accept` (`internal/rpc/server.go`) comprueba S, N, nombre y protocolo en cada petición; `Store.checkClusterParams` (`internal/store/store.go`) fija S y N en `cluster.json`. |
| G16 | Corrección | Ningún proceso trabaja con un almacén cuyo nombre lógico no es el que el archivo de miembros da a esa dirección. | `identity.Credentials.Client` (`internal/identity/identity.go`) exige el certificado `store/NOMBRE` al abrir la conexión; `Handshake` compara el nombre que responde. |
| G17 | Corrección | Ningún proceso arranca con un archivo de miembros que no liste exactamente S almacenes. | `config.Cluster.CheckMembers` (`internal/config/config.go`), llamado por `execute` (`cmd/dtn`) y `run` (`cmd/dtn-store`); `members.Validate` rechaza nombres o direcciones repetidos y direcciones que no son IP. |
| G18 | Límite | Un almacén que no responde al conectarse no se comprueba. | `Cluster.handshake` lo deja sospechoso y sigue; lo cubre `server.accept`, que vuelve a comprobarlo en cada petición. |
| G19 | Límite | Cambiar S o N exige empezar con la carpeta de datos vacía. Cambiar la dirección de un nodo exige cambiar el archivo de miembros. | `Store.checkClusterParams` rechaza arrancar con otros valores; `members.Load` lee las direcciones una vez, al arrancar. |
| G20 | Supuesto | El conjunto de almacenes no cambia mientras el sistema funciona. | No hay operación que lo cambie: cada proceso lee `deploy/members.json` al arrancar (`members.Load`). |
| G21 | Corrección | Ninguna petición se repite ni se dirige a otro almacén sin que lo decida el código del sistema. («Cómo se comunican los procesos») | `rpc.Dial` (`internal/rpc/client.go`): una conexión `passthrough` por almacén, con `WithDisableRetry`, `WithDisableServiceConfig` y `WithNoProxy`. Queda el reenvío de gRPC de una petición que ningún almacén empezó a procesar. |
| G22 | Límite | Un plazo vencido no dice si la petición tuvo efecto: una escritura con error tiene resultado incierto. | `client.operation` pone su `op_id` al error, y lo que no es un error del contrato lo convierte en `Unavailable`; `report` (`cmd/dtn`) añade «uncertain outcome: repeating is safe» en `upload` y `withdraw`. |

## Metadatos, subida y búsqueda

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G23 | Corrección | Con como mucho 2 almacenes caídos, la búsqueda devuelve todas las pistas confirmadas y no retiradas. («Dónde viven los metadatos de cada pista») | `scatter` (`internal/cluster/scatter.go`) pregunta a los 5; `Store.Search` filtra con `objects.Matches`; `Client.search` une, quita repetidos y marca `Complete` si `len(unreachable) < N`. |
| G24 | Supuesto | Los metadatos no se editan. («Dónde viven los metadatos de cada pista») | No existe la operación: `parse` (`cmd/dtn`) solo admite `upload`, `search`, `list`, `play`, `withdraw` y `panel`, y el panel ofrece las mismas operaciones. Un objeto no se puede cambiar: `Store.PutFrom` solo guarda bytes cuyo hash es su identificador. |
| G25 | Corrección | El mismo contenido de un manifiesto o una lápida produce siempre el mismo identificador, lo escriba quien lo escriba y con la implementación que sea. («Cómo se escriben los manifiestos y las lápidas») | `canon.Encode` (`internal/canon/canon.go`), `objects.EncodeManifest` y `EncodeTombstone`; `objects.DecodeObject` solo reconoce los bytes que esas funciones producen. Comprobado contra vectores del prototipo (`internal/testvectors`). |
| G26 | Corrección | El mismo título, artista o motivo con otra composición Unicode o con espacios en los extremos produce el mismo identificador. («Cómo se normalizan los textos de una pista») | `objects.NormalizeText` (NFC y sin espacios en los extremos), aplicada por `ValidateText` y `ValidateMetadata` antes de construir el manifiesto o la lápida. |
| G27 | Corrección | El resultado de una búsqueda no depende del orden en que respondan los almacenes. («Cómo se busca una pista») | `Client.search`: une en mapas y ordena por artista, título e identificador. |
| G28 | Límite | Si `complete = false`, puede faltar alguna pista confirmada y puede aparecer alguna retirada. El resultado lo indica. (contract.md, § 3.2) | `Client.search` devuelve lo que llegó dentro del plazo de `scatter`, con `Complete = false` y la lista `Unreachable`. |
| G29 | Límite | Una pista visible que aún no está confirmada puede aparecer o faltar, también con `complete = true`. (contract.md, § 3.2) | `Store.Search` devuelve todo manifiesto que el almacén guarda, desde que `Store.PutFrom` lo indexa, sin saber si ya tiene sus N réplicas. |
| G30 | Supuesto | Cada manifiesto y cada lápida tienen sus N réplicas: las perdidas se reponen antes de que un objeto acumule N pérdidas. (contract.md, § 3.2) | La regla de `Complete` en `Client.search` cuenta con ello; lo mantiene la reparación (`repair.plan`, `Repairer.restore`; G52). |
| G31 | Corrección | Toda pista visible tiene todos sus segmentos guardados con todas sus réplicas. («Cuándo se considera completa una subida») | `Client.upload`: paso 6, `putAll` escribe segmentos, segmento inicial y original, y se detiene al primer fallo; paso 7, el manifiesto, solo después. |
| G32 | Corrección | Si `upload` devuelve un identificador, la pista está confirmada y todos sus objetos tienen N réplicas. (contract.md, § 3.1) | `Client.upload` solo devuelve el identificador si `putAll` y después `Cluster.Put` del manifiesto terminan sin error, y `Cluster.Put` solo termina sin error con `confirmed == replicas`. |
| G33 | Límite | Una pista puede ser visible sin estar confirmada: mientras se escribe su manifiesto, o tras una subida fallida, hasta que se repite o la reparación completa sus réplicas. | `Cluster.Put` del manifiesto puede terminar con `Unavailable` con 1 o 2 réplicas escritas; lo completan repetir la subida (`Store.PutFrom` responde `existing`) o `repair.plan`. |
| G34 | Semántica | Un error al subir significa resultado incierto. Repetir la subida es seguro y la completa. | Los identificadores son el hash del contenido (`ids.Of`); `Store.PutFrom` es idempotente y renueva la antigüedad (`renewIfValid`). |
| G35 | Supuesto | Todos los clientes usan la misma versión de `ffmpeg` con los mismos argumentos. («Cómo se garantiza que repetir una subida produzca lo mismo») | `media.Tools.Encode` (`internal/media/media.go`) fija los argumentos y pide salida exacta (`+bitexact`); `client.New` registra la versión (`encoder`) en cada subida. No se comprueba entre clientes. |
| G36 | Corrección | Todo segmento de audio confirmado se puede decodificar junto con el segmento inicial de su pista. («Cómo se divide el audio en fragmentos») | `media.Tools.Encode` recodifica con ffmpeg y, antes de que se escriba nada, `checkSegments` (`internal/media/media.go`) decodifica todos los segmentos con el inicial delante: si alguno da error o no dura lo que debe, la subida termina con `Invalid`. En el prototipo es un supuesto. |
| G37 | Supuesto | Lo que se reproduce es la versión recodificada. El original se conserva aparte. | `Client.upload` guarda el original como un objeto más (`snapshot`), y `MakeManifest` lo apunta en `original`; la reproducción solo pide `init` y `segments`. |

## Retirada

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G38 | Corrección | Con como mucho 2 almacenes caídos, una pista cuya retirada se confirmó no aparece en ninguna búsqueda completa posterior; si se retiró la grabación, tampoco otra con el mismo original. («Cómo se retira una pista») | `Cluster.PutEverywhere` confirma la lápida con N copias; `Store.Search` devuelve todas sus lápidas; `Client.search` descarta las pistas retiradas y las de originales retirados. |
| G39 | Corrección | Retirar solo una pista no retira ninguna otra. | `objects.Tombstone.Withdraws`: una lápida sin `original` (`TrackOnly`) solo coincide con su `track_id`. |
| G40 | Objetivo | Tras la reparación, cada lápida está en todos los almacenes, y basta con que responda uno para ver la retirada. | `repair.plan` (`internal/repair/plan.go`): para una lápida, los destinos son todos los que no la tienen; las lápidas nunca se recortan ni se limpian. |
| G41 | Límite | El original se reconoce por su hash: recodificar o modificar el archivo esquiva la retirada. La retirada de solo la pista no protege una licencia. | `Tombstone.Withdraws` compara el hash del original, no el audio. |
| G42 | Supuesto | Una retirada no se deshace. | No existe petición que borre: la tabla `callers` (`internal/rpc/access.go`) no tiene ninguna, y `repair.plan` no propone borrar lápidas. |
| G43 | Corrección | Con como mucho 2 almacenes caídos, una subida nunca confirma una pista retirada, ni una cuya grabación se retiró, si la retirada se confirmó antes de empezar la subida. («Qué pasa al volver a subir una pista retirada») | `Client.upload`, paso 5: `tombstones(track_id, original)` antes de escribir nada; `Conflict` si hay lápida y `Unavailable` si no es concluyente. |
| G44 | Corrección | Un cliente sin el papel `curator` no puede retirar ninguna pista. («Quién puede retirar una pista») | `rpc.MayPut`: solo `curator` y `store` escriben lápidas. Lo aplica `server.Put` con la clase del objeto, que el almacén conoce al comprobar sus bytes en `Store.PutFrom`, antes de darle su nombre. `execute` (`cmd/dtn`) lo comprueba también antes de empezar. |
| G45 | Corrección | Con como mucho 2 almacenes caídos, el cliente nunca toma por vigente una pista cuya retirada se confirmó. («Cómo encuentra el cliente la lápida de una pista») | `Client.openTrack` consulta `Client.tombstones` antes de reproducir; la consulta es concluyente si `len(unreachable) < N`. |
| G46 | Límite | Con 3 o más almacenes caídos, o en el lado pequeño de una partición, `play` puede reproducir una pista retirada, y lo indica. | `Client.OpenPlayback` pasa `WithdrawalChecked: conclusive`, y `Session.beginOutput` lo emite en `started`. |
| G47 | Límite | Un almacén que tarda más de `DTN_SEARCH_TIMEOUT_MS` en responder cuenta como no respondido. Con 3 o más así, por carga y no por caída, `upload` responde `Unavailable` y `play` lo indica, igual que si estuvieran caídos. | `Client.tombstones` limita la consulta a `SearchTimeout`; `Client.Search` usa el mismo plazo para toda la búsqueda. |

## Almacén

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G48 | Corrección | Toda escritura confirmada por un almacén sobrevive a la caída y el reinicio de su proceso. («Cómo guarda un almacén sus objetos») | `writeAtomically` (`internal/store/store.go`): archivo temporal, `fsync`, renombrado y `fsync` del directorio antes de que `Store.PutFrom` responda; `Store.recover` reconstruye el índice al arrancar, antes de que `cmd/dtn-store` empiece a escuchar. |
| G49 | Supuesto | El disco respeta `fsync`. Todos los volúmenes están en el mismo disco físico. | Despliegue: `cluster.sh` crea un volumen Docker por nodo en la misma máquina. |
| G50 | Corrección | Un almacén nunca entrega un objeto cuyo hash no coincida con su identificador. («Cómo se detecta la corrupción») | `Store.GetTo` comprueba el hash entero antes de enviar el primer byte y aparta la copia a cuarentena (`Corrupt`); `Store.PutFrom` rechaza lo que no coincide (`Invalid`); `Store.Scrub` lo recorre todo cada `DTN_SCRUB_INTERVAL_SECONDS`; `renewIfValid` no confirma una copia dañada. |
| G51 | Corrección | Un almacén nunca tiene más de `DTN_STORE_CONCURRENCY` peticiones en curso, ni más de `DTN_BACKGROUND_CONCURRENCY` de trabajo de fondo. («Qué hace un almacén cuando está al máximo de peticiones») | `Store.admit`: rechaza en el acto con `Unavailable` de saturación. `Ping` y `Stats` no pasan por él, a propósito. En [E4](../experiments/E4-carga-y-conflictos.md) no se pasó de 8 en ninguna ejecución. |

## Reparación y limpieza

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G52 | Objetivo | Tras perderse un almacén, cada objeto vuelve a tener N réplicas en como mucho `DTN_STORE_LOST_SECONDS` más dos periodos de reparación, si quedan almacenes vivos suficientes. («Cómo se recupera la redundancia perdida») | `Repairer.probed` (`internal/repair/repair.go`) da al almacén por perdido y pide una ronda (`notice`); `presumption` deja de contar su inventario; `plan` elige destinos; `Repairer.restore` copia. Medido en [E3](../experiments/E3-pares-de-fallos.md): 3 copias de nuevo en 0,1–12,6 s con plazos cortos y en 67–72 s con los de por defecto. Si el almacén que debe copiar está vivo pero no lo consigue, lo releva otro que tenga el objeto tras dos periodos de reparación más (`reliefRounds`, `plan`): 20–23 s con plazos cortos. |
| G53 | Objetivo | Con dos componentes caídos cualesquiera, quedan almacenes vivos que reparan. | `cmd/dtn-store` arranca `Repairer.Run` dentro de cada almacén; cada uno decide con su propia vista y solo repara aquello de lo que es responsable (`plan`). |
| G54 | Límite | Mientras un almacén calla sin darse por perdido, los objetos que guarda tienen una réplica menos. | `Repairer.presumption`: siguen contando las réplicas de su último inventario. |
| G55 | Límite | Mientras algún almacén no responde, no se recortan copias de más ni se borra nada. | `repair.plan`: ambas cosas exigen `complete`, que respondieran todos. |
| G56 | Límite | Un objeto escrito en un sustituto se queda ahí cuando vuelve el almacén que le tocaba. | `repair.plan`: solo repone si hay menos de N réplicas, y solo recorta si los N primeros del orden ya lo tienen. |
| G57 | Límite | Si quien repara se reinicia, vuelve a contar desde cero el tiempo que lleva callado cada almacén. | `Repairer.peers` (`silentSince`) vive en memoria. |
| G58 | Corrección | Un objeto referenciado por una pista vigente nunca se borra. («Qué se hace con los objetos que nadie usa») | `repair.inUse` marca segmentos, segmento inicial y original de todo manifiesto no retirado; `plan` solo propone borrar datos sin marcar, y solo con todos respondiendo. |
| G59 | Corrección | Un objeto escrito hace menos de `DTN_GC_GRACE_SECONDS` nunca se borra, aunque el almacén se reinicie o cambie la hora del sistema. («Cómo borra un almacén un objeto sin uso») | `Store.DeleteIfOlder`: comprueba la antigüedad y borra bajo el mismo cerrojo; la antigüedad usa la lectura monótona de `time.Now`, y `Store.recover` la pone a 0 al arrancar. |
| G60 | Supuesto | Toda subida termina antes de `DTN_GC_GRACE_SECONDS`. | `client.operation` corta la subida a `DTN_UPLOAD_TIMEOUT_SECONDS`; se cumple mientras se cumpla G63. |
| G61 | Límite | Un almacén que se reinicia más a menudo que `DTN_GC_GRACE_SECONDS` no borra nada. | `Store.recover` pone a 0 la antigüedad de todo. |

## Plazos, partición y seguridad

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G62 | Objetivo | Toda operación termina en como mucho su plazo total. («Cuánto puede durar una operación») | `client.operation` da a cada una su plazo (`UploadTimeout`, `SearchTimeout`, `WithdrawTimeout`); en `play`, `Session.read` limita cada segmento a `DTN_GIVE_UP_SECONDS`. |
| G63 | Supuesto | `DTN_UPLOAD_TIMEOUT_SECONDS` es mucho menor que `DTN_GC_GRACE_SECONDS`. («Cuánto puede durar una operación») | Valores por defecto: 600 frente a 86 400 (`config.LoadClient` y `config.LoadStore`). No se comprueba entre procesos: el cliente y el almacén se configuran por separado. |
| G64 | Corrección | Durante una partición, ninguna subida ni retirada se confirma en un lado con menos de N almacenes alcanzables. («Qué pasa durante una partición») | `Cluster.Put` y `Cluster.PutEverywhere` solo confirman con N respuestas; la subida no escribe sin una consulta de lápidas concluyente. |
| G65 | Corrección | Ningún lado entrega nunca datos distintos de los subidos. | Las comprobaciones de hash de G6 y G50. |
| G66 | Límite | Una retirada que respondió `Unavailable` en el lado pequeño puede acabar aplicada al sanar. | `Cluster.PutEverywhere` deja la lápida en los almacenes que alcanza; `repair.plan` la copia a todos. |
| G67 | Objetivo | Tras sanar, las lápidas llegan a todos los almacenes y cada objeto vuelve a N réplicas en el tiempo de reconciliación, que se mide. | El `keepalive` de `internal/rpc/rpc.go` descubre en 10 s las conexiones muertas; `Repairer.probed` ve volver a los almacenes y pide una ronda. Medido: 1,4–3,7 s con plazos cortos («Qué pasa durante una partición»). |
| G68 | Corrección | Una petición de un cliente sin el papel necesario nunca tiene efecto en ningún almacén. («Quién puede hacer qué») | `server.accept` comprueba el papel contra `callers` antes de toda operación; en `put`, `MayPut` se aplica dentro de `Store.PutFrom` antes del renombrado. Una conexión sin certificado válido no llega a ninguna operación (`Credentials.Server`: `RequireAndVerifyClientCert`). |
| G69 | Corrección | Ningún proceso sin certificado de `store` recibe réplicas ni inventarios. | `callers`: `survey` e `inventory` solo para `store`; `Repairer.copy` envía por conexiones abiertas con `Credentials.Client`, que exige `store/NOMBRE`. |
| G70 | Límite | No hay revocación: un certificado robado vale hasta que se vuelven a crear la autoridad y todos los certificados. | `identity.Authority.Issue` emite certificados de un año (`validity`); no hay lista de revocación. |
| G71 | Límite | No hay cuotas: un `uploader` puede llenar los discos dentro de los límites de cada subida. | Solo `DTN_MAX_UPLOAD_BYTES` y `DTN_MAX_UPLOAD_SECONDS` (`Client.snapshot`, `media.Tools.Check`). |
| G72 | Supuesto | Un almacén autenticado no miente, y la clave de la autoridad no sale de la máquina anfitriona. | Fuera del código: `cluster.sh` guarda la clave en `deploy/certs` y entrega a cada nodo solo la suya. |

## Panel web

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G73 | Corrección | La página muestra los mismos eventos que `dtn play --json`, en el mismo orden. («Cómo se usa el sistema desde un navegador») | `Panel.playback` (`internal/panel/panel.go`) devuelve los de `Session.Events`. |
| G74 | Corrección | Detener una reproducción desde el panel libera el decodificador y la salida de audio, y deja el resumen. («Cómo se usa el sistema desde un navegador») | `Panel.stop` llama a `Session.Stop` y espera a que termine. |
| G75 | Supuesto | Quien tiene acceso a la propia máquina es de confianza: el panel no tiene usuarios ni contraseñas. («Cómo se usa el sistema desde un navegador») | `Panel.Serve` escucha solo en `127.0.0.1`, y `Panel.Handler` rechaza lo que venga de otra máquina o de otra página web. |
| G76 | Límite | Una sola reproducción a la vez por panel. («Cómo se usa el sistema desde un navegador») | `Panel.play` detiene la que suena o se está abriendo antes de abrir otra. |

## Valores que usan las garantías

| Variable | Valor | Para qué |
|---|---|---|
| `DTN_BUFFER_SECONDS` / `DTN_PREROLL_SECONDS` | 16 / 4 | Audio pedido por delante y audio necesario para empezar a sonar (G7). |
| `DTN_HEDGE_MIN_MS` | 20 | Mínimo del retraso de duplicación (G7). |
| `DTN_TIMEOUT_MIN_MS` / `DTN_TIMEOUT_MAX_MS` | 200 / 2000 | Límites del plazo de sospecha (G5, G7, G13). |
| `DTN_RETRY_BUDGET` | 0,2 | Presupuesto de reintentos y duplicaciones (G14). |
| `DTN_MIN_WRITE_MBPS` | 2,5 | Caudal de disco que da el plazo de cada escritura y de cada copia de la reparación según su tamaño (G1, G5, G52). El prototipo sigue en 10. |
| `DTN_GIVE_UP_SECONDS` | 30 | Tiempo sin conseguir un segmento antes de `Unavailable` (G8). |
| `DTN_SEARCH_TIMEOUT_MS` | 2000 | Plazo de la búsqueda y de la consulta de lápidas (G47). |
| `DTN_STORE_LOST_SECONDS` / `DTN_REPAIR_INTERVAL_SECONDS` | 60 / 30 | Cuándo se da un almacén por perdido y cada cuánto se repara (G52). |
| `DTN_GC_GRACE_SECONDS` / `DTN_UPLOAD_TIMEOUT_SECONDS` | 86 400 / 600 | Periodo de gracia de la limpieza y plazo de una subida (G59, G60). |

`DTN_STORE_LOST_SECONDS`, `DTN_MIN_WRITE_MBPS`, `DTN_HEDGE_MIN_MS` y `DTN_RETRY_BUDGET` se fijaron con medidas en los cinco nodos (experimento [E5](../experiments/E5-ajuste-de-plazos.md); decisions.md, «Valores fijados con medidas»). Los demás son el punto de partida de «Parámetros».
